// Package sftpstore delivers verified staging files to remote SFTP paths.
package sftpstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"webshare-download-queue/internal/webshare"
)

// Store describes an authenticated SFTP server. Host keys are intentionally
// not verified per the application deployment decision.
type Store struct {
	Host, Port, Username, Password string
	mu                             sync.Mutex
}

func (s *Store) connect(ctx context.Context) (*sftp.Client, func(), error) {
	port := s.Port
	if port == "" {
		port = "22"
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return nil, nil, errors.New("invalid SFTP port")
	}
	if s.Host == "" {
		return nil, nil, errors.New("SFTP host is required")
	}
	addr := net.JoinHostPort(s.Host, port)
	connection, err := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, nil, fmt.Errorf("connect to SFTP: %w", err)
	}
	config := &ssh.ClientConfig{
		User:            s.Username,
		Auth:            []ssh.AuthMethod{ssh.Password(s.Password)},
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
	}
	if err := connection.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		_ = connection.Close()
		return nil, nil, fmt.Errorf("set SFTP handshake deadline: %w", err)
	}
	stopOnCancel, watcherDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-ctx.Done():
			_ = connection.Close()
		case <-stopOnCancel:
		}
	}()
	sshConnection, channels, requests, err := ssh.NewClientConn(connection, addr, config)
	if err != nil {
		close(stopOnCancel)
		<-watcherDone
		_ = connection.Close()
		return nil, nil, fmt.Errorf("authenticate to SFTP: %w", err)
	}
	if err := connection.SetDeadline(time.Time{}); err != nil {
		close(stopOnCancel)
		<-watcherDone
		_ = sshConnection.Close()
		return nil, nil, fmt.Errorf("clear SFTP handshake deadline: %w", err)
	}
	sshClient := ssh.NewClient(sshConnection, channels, requests)
	client, err := sftp.NewClient(sshClient)
	if err != nil {
		close(stopOnCancel)
		<-watcherDone
		_ = sshClient.Close()
		return nil, nil, fmt.Errorf("start SFTP session: %w", err)
	}
	closeClient := func() {
		close(stopOnCancel)
		<-watcherDone
		_ = client.Close()
		_ = sshClient.Close()
	}
	return client, closeClient, nil
}

// Upload streams a staging file to dir/name, adding a suffix instead of overwriting.
func (s *Store) Upload(ctx context.Context, local, dir, name string, size int64, progress func(int64)) (result string, retErr error) {
	dir = strings.TrimSpace(dir)
	if !webshare.ValidFilename(name) || size < 0 || dir == "" ||
		strings.ContainsRune(dir, 0) || hasParentComponent(dir) {
		return "", errors.New("invalid remote destination or file size")
	}
	file, err := os.Open(local)
	if err != nil {
		return "", fmt.Errorf("open staging file: %w", err)
	}
	fileClosed := false
	defer func() {
		if !fileClosed {
			if err := file.Close(); err != nil {
				retErr = errors.Join(retErr, fmt.Errorf("close staging file: %w", err))
			}
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return "", fmt.Errorf("inspect staging file: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() != size {
		return "", fmt.Errorf("staging size %d does not match expected size %d", info.Size(), size)
	}
	client, closeClient, err := s.connect(ctx)
	if err != nil {
		return "", err
	}
	defer closeClient()
	if err := client.MkdirAll(dir); err != nil {
		return "", fmt.Errorf("create remote directory: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	base := strings.TrimSuffix(name, filepath.Ext(name))
	ext := filepath.Ext(name)
	target := name
	for index := 0; ; index++ {
		if index > 0 {
			target = fmt.Sprintf("%s (%d)%s", base, index, ext)
		}
		remote := path.Join(dir, target)
		if _, err := client.Lstat(remote); errors.Is(err, os.ErrNotExist) {
			break
		} else if err != nil {
			return "", fmt.Errorf("check remote filename: %w", err)
		}
	}

	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", fmt.Errorf("create upload nonce: %w", err)
	}
	tmp := path.Join(dir, "."+target+"."+hex.EncodeToString(nonce[:])+".part")
	out, err := client.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	if err != nil {
		return "", fmt.Errorf("create remote temporary file: %w", err)
	}
	removeTemp := true
	outClosed := false
	defer func() {
		if !outClosed {
			retErr = errors.Join(retErr, out.Close())
		}
		if removeTemp {
			if err := client.Remove(tmp); err != nil && !errors.Is(err, os.ErrNotExist) {
				cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				cleanupClient, closeCleanup, connectErr := s.connect(cleanupCtx)
				if connectErr == nil {
					err = cleanupClient.Remove(tmp)
					closeCleanup()
				} else {
					err = errors.Join(err, connectErr)
				}
				cancel()
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					retErr = errors.Join(retErr, fmt.Errorf("remove remote temporary file: %w", err))
				}
			}
		}
	}()
	buf := make([]byte, 64*1024)
	var sent int64
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		n, readErr := file.Read(buf)
		if n > 0 {
			written, writeErr := out.Write(buf[:n])
			if writeErr != nil {
				return "", fmt.Errorf("write remote temporary file: %w", writeErr)
			}
			if written != n {
				return "", io.ErrShortWrite
			}
			sent += int64(n)
			if progress != nil {
				progress(sent)
			}
			if err := ctx.Err(); err != nil {
				return "", err
			}
		}
		if readErr != nil {
			if readErr == io.EOF {
				break
			}
			return "", fmt.Errorf("read staging file: %w", readErr)
		}
	}
	if sent != size {
		return "", fmt.Errorf("uploaded %d bytes; expected %d", sent, size)
	}
	if err := file.Close(); err != nil {
		fileClosed = true
		return "", fmt.Errorf("close staging file: %w", err)
	}
	fileClosed = true
	if err := out.Close(); err != nil {
		outClosed = true
		return "", fmt.Errorf("close remote file: %w", err)
	}
	outClosed = true
	remote := path.Join(dir, target)
	// Standard SFTP rename is atomic and refuses to replace an existing target.
	// The mutex also serializes suffix selection among this process's workers.
	if err := client.Rename(tmp, remote); err != nil {
		return "", fmt.Errorf("publish remote file: %w", err)
	}
	removeTemp = false
	info, err = client.Stat(remote)
	if err != nil {
		return "", fmt.Errorf("verify remote file: %w", err)
	}
	if info.Size() != size {
		_ = client.Remove(remote)
		return "", fmt.Errorf("remote size %d does not match expected size %d", info.Size(), size)
	}
	return remote, nil
}

func hasParentComponent(dir string) bool {
	for _, part := range strings.Split(strings.ReplaceAll(dir, `\`, "/"), "/") {
		if part == ".." {
			return true
		}
	}
	return false
}
