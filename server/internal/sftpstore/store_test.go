package sftpstore

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

func TestUploadCreatesDirectoriesAndDoesNotClobberConcurrentFiles(t *testing.T) {
	store, root := startSFTP(t)
	dir := "deep/new/destination"
	local := t.TempDir()
	put := func(id int) (string, error) {
		data := bytes.Repeat([]byte{byte(id)}, 96*1024)
		file := filepath.Join(local, fmt.Sprint(id))
		if err := os.WriteFile(file, data, 0600); err != nil {
			return "", err
		}
		var last int64
		dest, err := store.Upload(t.Context(), file, dir, "archive.zip", int64(len(data)), func(n int64) {
			if n <= last || n > int64(len(data)) {
				t.Errorf("bad progress from %d to %d", last, n)
			}
			last = n
		})
		if err != nil {
			return "", err
		}
		got, err := os.ReadFile(filepath.Join(root, dest))
		if err != nil || !bytes.Equal(data, got) || last != int64(len(data)) {
			t.Errorf("corrupt upload %d: size=%d progress=%d err=%v", id, len(got), last, err)
		}
		return dest, nil
	}
	if dest, err := put(0); err != nil || dest != path.Join(dir, "archive.zip") {
		t.Fatalf("first upload = %q, %v", dest, err)
	}
	const n = 5
	var wg sync.WaitGroup
	names := make([]string, n)
	for id := range n {
		wg.Go(func() {
			dest, err := put(id + 1)
			if err != nil {
				t.Errorf("upload %d: %v", id+1, err)
			}
			names[id] = dest
		})
	}
	wg.Wait()
	for i := 1; i <= n; i++ {
		if !slices.Contains(names, path.Join(dir, fmt.Sprintf("archive (%d).zip", i))) {
			t.Errorf("missing suffix %d in %v", i, names)
		}
	}
	got, err := os.ReadFile(filepath.Join(root, dir, "archive.zip"))
	if err != nil || !bytes.Equal(got, make([]byte, 96*1024)) {
		t.Errorf("original file changed")
	}
	entries, err := os.ReadDir(filepath.Join(root, dir))
	if err != nil || len(entries) != n+1 {
		t.Errorf("unexpected remote entries: %v, %v", entries, err)
	}
}

func TestUploadCancellationCleansPartial(t *testing.T) {
	store, root := startSFTP(t)
	data := make([]byte, 256*1024)
	local := filepath.Join(t.TempDir(), "staged")
	if err := os.WriteFile(local, data, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := store.Upload(ctx, local, "folder", "final.bin", int64(len(data)), func(int64) { cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Upload = %v", err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "folder"))
	if err != nil || len(entries) != 0 {
		t.Errorf("expected empty destination: %v, %v", entries, err)
	}
}

func TestUploadRejectsBadMetadata(t *testing.T) {
	store, root := startSFTP(t)
	local := filepath.Join(t.TempDir(), "staged")
	if err := os.WriteFile(local, []byte("ab"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		dir, name string
		size      int64
	}{
		{"dest", "../escape", 2}, {"dest", `..\escape`, 2}, {"dest/../elsewhere", "f", 2},
		{"dest", "f", 3}, {"dest", "f", 1}, {"dest", "f", -1},
	} {
		if _, err := store.Upload(t.Context(), local, tc.dir, tc.name, tc.size, nil); err == nil {
			t.Errorf("accepted bad upload %+v", tc)
		}
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 0 {
		t.Errorf("expected untouched server: %v, %v", entries, err)
	}
}

func startSFTP(t *testing.T) (Store, string) {
	t.Helper()
	root := t.TempDir()
	pw := rand.Text()
	cfg := &ssh.ServerConfig{PasswordCallback: func(meta ssh.ConnMetadata, candidate []byte) (*ssh.Permissions, error) {
		if meta.User() != "fixture" || string(candidate) != pw {
			return nil, errors.New("bad fixture authentication")
		}
		return nil, nil
	}}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	cfg.AddHostKey(signer)
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			wg.Go(func() {
				defer func() { _ = conn.Close() }()
				s, chans, reqs, err := ssh.NewServerConn(conn, cfg)
				if err != nil {
					return
				}
				defer func() { _ = s.Close() }()
				go ssh.DiscardRequests(reqs)
				for ch := range chans {
					if ch.ChannelType() != "session" {
						_ = ch.Reject(ssh.UnknownChannelType, "session required")
						continue
					}
					c, rq, err := ch.Accept()
					if err != nil {
						return
					}
					for request := range rq {
						var subsystem struct{ Name string }
						ok := request.Type == "subsystem" && ssh.Unmarshal(request.Payload, &subsystem) == nil && subsystem.Name == "sftp"
						_ = request.Reply(ok, nil)
						if ok {
							server, err := sftp.NewServer(c, sftp.WithServerWorkingDirectory(root))
							if err != nil {
								t.Error(err)
								return
							}
							if err := server.Serve(); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) {
								// Cancellation deliberately interrupts an in-flight packet.
								if !errors.Is(err, io.ErrUnexpectedEOF) {
									t.Logf("fixture connection ended: %v", err)
								}
							}
							_ = server.Close()
							break
						}
					}
					_ = c.Close()
				}
			})
		}
	})
	t.Cleanup(func() { _ = l.Close(); wg.Wait() })
	host, port, err := net.SplitHostPort(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return Store{Host: host, Port: port, Username: "fixture", Password: pw}, root
}
