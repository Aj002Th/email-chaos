// Command imap-chaos serves a configurable IMAP mailbox for stability tests.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"net"

	"imap-chaos/internal/config"
	imapchaos "imap-chaos/internal/imap"
	"imap-chaos/internal/store"
)

func listen(addr string) (net.Listener, error) {
	return net.Listen("tcp", addr)
}

func main() {
	os.Exit(Run(os.Args[1:], os.Stderr))
}

// Run loads the config, listens, and serves until the listener closes.
// It returns 2 when the config cannot be loaded and 1 on any other error.
func Run(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("imap-chaos", flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("config", "config.json", "path to the JSON config")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load(*path)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	ln, err := listen(cfg.ListenAddr)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	users := store.New(cfg.Global.InitialMail, cfg.Global.NewMail)
	server := imapchaos.NewServer(cfg, users)
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-stop
		ln.Close()
	}()
	err = imapchaos.Accept(ln, server, cfg)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
