// gobird is a browser window on Ladybird's engine that a person and an agent take turns in.
package main

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	gio "gioui.org/app"
	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xproto"
)

func main() {
	home, _ := os.UserHomeDir()
	profiles := flag.String("profiles", filepath.Join(home, ".local/share/gobird"), "directory that holds the profiles")
	first := flag.String("profile", "default", "profile of the first Space")
	startAsAgent := flag.Bool("agent", false, "start with the agent in control")
	flag.Usage = func() {
		fmt.Fprint(os.Stderr, `usage: gobird [-agent] [-profile NAME] [-profiles DIR] [URL]

For the agent, in a running gobird:
  gobird do spaces                list the Spaces
  gobird do new SPACE PROFILE     make one that the agent controls
  gobird do [@SPACE] COMMAND      without a Space, in the only one that the agent controls

  read [all]                      the visible part of the page as text, or all of it, with controls numbered as [N]
  click N, hover N, fill N TEXT   act on control N, scrolling to it if needed
  type TEXT, key NAME             into whatever has the focus; Enter, Tab, Escape, Backspace, Up, Down, ...
  open URL, wait TEXT             wait takes at most 15 s
  scroll NOTCHES                  negative is up
  status, shot FILE, click X Y    the picture and the position are in pixels
  tabs, tab N, newtab URL, closetab N
`)
	}
	flag.Parse()
	log.SetFlags(0)
	run := func() error { return browse(*profiles, *first, *startAsAgent, flag.Arg(0)) }
	if flag.Arg(0) == "do" {
		run = func() error { return sendCommand(flag.Args()[1:]) }
	}
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func browse(profiles, profile string, startAsAgent bool, url string) error {
	profiles, err := filepath.Abs(profiles)
	if err != nil {
		return err
	}
	w := newWindow()
	a := newApp(profiles, screenOfDesktop(), w)
	listener, err := serveAgent(a)
	if err != nil {
		return err
	}
	if url == "" {
		url = "about:blank"
	}
	c := human
	if startAsAgent {
		c = agent
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	ended := make(chan error, 1)
	go func() {
		ended <- w.run(a, func() error {
			_, err := a.newSpace("main", profile, c, url)
			return err
		})
	}()
	go func() {
		var err error
		select {
		case err = <-ended:
		case <-signals:
		}
		listener.Close()
		if err = errors.Join(err, a.close()); err != nil {
			log.Fatal(err)
		}
		os.Exit(0)
	}()
	gio.Main() // it needs this goroutine, and never returns
	return nil
}

// screenOfDesktop asks X11, which also answers under Wayland, as Gio does not tell.
func screenOfDesktop() screenSize {
	x, err := xgb.NewConn()
	if err != nil {
		return screenSize{1920, 1080}
	}
	defer x.Close()
	screen := xproto.Setup(x).DefaultScreen(x)
	return screenSize{int(screen.WidthInPixels), int(screen.HeightInPixels)}
}
