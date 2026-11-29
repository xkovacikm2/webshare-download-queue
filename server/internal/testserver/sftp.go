// Package testserver hosts isolated SFTP fixtures for integration tests.
package testserver

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// ListenSFTP starts a password-protected test SFTP server on addr and serves root.
func ListenSFTP(ctx context.Context, addr, root, username, password string) (net.Addr, error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return nil, fmt.Errorf("create SFTP fixture root: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "upload"), 0700); err != nil {
		return nil, fmt.Errorf("create SFTP fixture directory: %w", err)
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate SFTP fixture key: %w", err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		return nil, fmt.Errorf("create SFTP fixture signer: %w", err)
	}
	config := &ssh.ServerConfig{PasswordCallback: func(meta ssh.ConnMetadata, candidate []byte) (*ssh.Permissions, error) {
		if meta.User() != username || string(candidate) != password {
			return nil, errors.New("invalid SFTP fixture credentials")
		}
		return nil, nil
	}}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("listen for SFTP fixture: %w", err)
	}
	var mu sync.Mutex
	connections := make(map[net.Conn]struct{})
	go func() {
		<-ctx.Done()
		_ = listener.Close()
		mu.Lock()
		for conn := range connections {
			_ = conn.Close()
		}
		mu.Unlock()
	}()
	go func() {
		for {
			raw, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			connections[raw] = struct{}{}
			mu.Unlock()
			go func() {
				defer func() {
					mu.Lock()
					delete(connections, raw)
					mu.Unlock()
					_ = raw.Close()
				}()
				conn, channels, requests, err := ssh.NewServerConn(raw, config)
				if err != nil {
					return
				}
				defer func() { _ = conn.Close() }()
				go ssh.DiscardRequests(requests)
				for channel := range channels {
					if channel.ChannelType() != "session" {
						_ = channel.Reject(ssh.UnknownChannelType, "session required")
						continue
					}
					stream, requests, err := channel.Accept()
					if err != nil {
						return
					}
					for request := range requests {
						var subsystem struct{ Name string }
						ok := request.Type == "subsystem" && ssh.Unmarshal(request.Payload, &subsystem) == nil && subsystem.Name == "sftp"
						_ = request.Reply(ok, nil)
						if !ok {
							continue
						}
						server, err := sftp.NewServer(stream, sftp.WithServerWorkingDirectory(root))
						if err == nil {
							_ = server.Serve()
							_ = server.Close()
						}
						break
					}
					_ = stream.Close()
				}
			}()
		}
	}()
	return listener.Addr(), nil
}
