// Command fakesftp serves a loopback-only SFTP endpoint for end-to-end tests.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"

	"webshare-download-queue/internal/testserver"
)

func run(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("fakesftp", flag.ContinueOnError)
	addr := flags.String("addr", "127.0.0.1:8022", "loopback listen address")
	root := flags.String("root", "", "temporary SFTP root")
	username := flags.String("username", "fixture", "fixture username")
	password := flags.String("password", "fixture", "fixture password")
	if err := flags.Parse(args); err != nil {
		return err
	}
	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("SFTP fixture must bind to a loopback IP")
	}
	if *root == "" {
		return fmt.Errorf("root is required")
	}
	address, err := testserver.ListenSFTP(ctx, *addr, *root, *username, *password)
	if err != nil {
		return err
	}
	log.Printf("fake SFTP listening on %s", address)
	<-ctx.Done()
	return nil
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil {
		log.Fatal(err)
	}
}
