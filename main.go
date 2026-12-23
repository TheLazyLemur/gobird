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
	"gioui.org/unit"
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
  gobird nodejs [FILE | -e CODE]  run a script that uses ego's SDK, by default from standard input
  gobird skill                    the guide to such scripts

  gobird do spaces                list the Spaces
  gobird do new SPACE PROFILE     make one that the agent controls
  gobird do [@SPACE] COMMAND      SPACE is a name or a number; without it, in the only one that the agent controls

  read [all]                      the visible part of the page as text, or all of it, with controls numbered as [N]
  click N, hover N, fill N TEXT   act on control N, scrolling to it if needed
  type TEXT, key NAME             into whatever has the focus; Enter, Tab, Escape, Backspace, Up, Down, ...
  select N OPTION, upload [N] FILE  N is a button that opens a file picker, if there is no plain input
  dialog ok|cancel [TEXT]         answer what the page asks, which read and status show
  open URL, wait [60s] TEXT       wait takes at most 15 s, unless told otherwise
  downloads                       those since gobird started
  give, close                     hand the Space back to the human, or close it
  scroll NOTCHES                  negative is up
  status, shot FILE, click X Y    the picture and the position are in pixels
  tabs, tab N, newtab URL, closetab N
`)
	}
	flag.Parse()
	log.SetFlags(0)
	run := func() error { return browse(*profiles, *first, *startAsAgent, flag.Arg(0)) }
	switch flag.Arg(0) {
	case "do":
		run = func() error { return sendCommand(flag.Args()[1:]) }
	case "nodejs":
		run = func() error { return runScript(flag.Args()[1:]) }
	case "skill":
		run = func() error { fmt.Print(guide()); return nil }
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
	if w.warning = matchEngine(); w.warning != "" {
		log.Print(w.warning)
	}
	screen, managed := screenOfDesktop()
	if !managed { // nobody else can make it larger, as on a virtual display
		w.Option(gio.Size(unit.Dp(screen.w), unit.Dp(screen.h)))
	}
	a := newApp(profiles, screen, w)
	listener, err := serveAgent(a)
	if err != nil {
		return err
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
			if !flagGiven("profile") {
				if found, err := a.restore(); err != nil {
					log.Print("restoring: ", err)
				} else if found {
					go a.keepSaved()
					if url == "" {
						return nil
					}
					s := a.shownSpace()
					return s.newTab(s.who(), url)
				}
			}
			_, err := a.newSpace("main", profile, c, url)
			go a.keepSaved()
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
		a.save()
		if err = errors.Join(err, a.close()); err != nil {
			log.Fatal(err)
		}
		os.Exit(0)
	}()
	gio.Main() // it needs this goroutine, and never returns
	return nil
}

func flagGiven(name string) (given bool) {
	flag.Visit(func(f *flag.Flag) { given = given || f.Name == name })
	return given
}

const managerSign = "_NET_SUPPORTING_WM_CHECK"

// screenOfDesktop asks X11, which also answers under Wayland, as Gio does not tell. It also tells if there is a window
// manager.
func screenOfDesktop() (size screenSize, managed bool) {
	x, err := xgb.NewConn()
	if err != nil {
		return screenSize{1920, 1080}, true
	}
	defer x.Close()
	screen := xproto.Setup(x).DefaultScreen(x)
	managed = true
	if atom, err := xproto.InternAtom(x, false, uint16(len(managerSign)), managerSign).Reply(); err == nil {
		sign, err := xproto.GetProperty(x, false, screen.Root, atom.Atom, xproto.AtomWindow, 0, 1).Reply()
		managed = err != nil || sign.ValueLen > 0
	}
	return screenSize{int(screen.WidthInPixels), int(screen.HeightInPixels)}, managed
}
