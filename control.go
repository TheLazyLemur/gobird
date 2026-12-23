package main

import (
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

func socketPath() string {
	if path := os.Getenv("GOBIRD_SOCKET"); path != "" {
		return path
	}
	return filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "gobird.sock")
}

// serveAgent takes one command a connection, and answers it with ok and then its output, or with error.
func serveAgent(a *app) (net.Listener, error) {
	path := socketPath()
	if c, err := net.Dial("unix", path); err == nil {
		c.Close()
		return nil, errors.New("gobird is already running")
	}
	os.Remove(path)
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	os.Chmod(path, 0o600)
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				line, _ := io.ReadAll(c)
				if out, err := runCommand(a, string(line)); err != nil {
					fmt.Fprint(c, "error: ", err)
				} else {
					fmt.Fprint(c, "ok\n", out)
				}
			}()
		}
	}()
	return listener, nil
}

// runCommand acts in the Space named by a leading @NAME, or else in the only one that the agent controls,
// or else in the one shown.
func runCommand(a *app, line string) (string, error) {
	name, rest, _ := strings.Cut(line, " ")
	wanted := ""
	if strings.HasPrefix(name, "@") {
		wanted = name[1:]
		name, rest, _ = strings.Cut(rest, " ")
	}
	switch name {
	case "spaces":
		var out []string
		for _, s := range a.list() {
			out = append(out, fmt.Sprintf("%s(profile=%s controller=%s tabs=%d)", s.name, s.profile, s.who(), len(s.list())))
		}
		return strings.Join(out, "\n"), nil
	case "new":
		words := strings.Fields(rest)
		if len(words) != 2 {
			return "", errors.New("usage: new SPACE PROFILE")
		}
		_, err := a.newSpace(words[0], words[1], agent, "about:blank")
		return "", err
	}
	s, err := pickSpace(a, wanted)
	if err != nil {
		return "", err
	}
	number := func(run func(controller, int) error) (string, error) {
		n, err := strconv.Atoi(rest)
		if err != nil {
			return "", fmt.Errorf("usage: %s NUMBER", name)
		}
		return "", run(agent, n)
	}
	switch name {
	case "status":
		v := s.tab()
		return fmt.Sprintf("space=%s controller=%s url=%s title=%q", s.name, s.who(), v.url(), v.title()), nil
	case "read":
		return s.tab().read(rest == "all")
	case "wait":
		return "", s.wait(rest, 15*time.Second)
	case "hover":
		return number(s.hover)
	case "fill":
		first, text, _ := strings.Cut(rest, " ")
		ref, err := strconv.Atoi(first)
		if err != nil {
			return "", errors.New("usage: fill ELEMENT TEXT")
		}
		return "", s.fill(agent, ref, text)
	case "shot":
		return rest, writePNG(rest, s.tab().frame())
	case "tabs":
		var out []string
		for i, v := range s.list() {
			out = append(out, fmt.Sprintf("%d:%s", i, v.url()))
		}
		return strings.Join(out, "\n"), nil
	case "tab":
		return number(s.selectTab)
	case "closetab":
		return number(s.closeTab)
	case "newtab":
		return "", s.newTab(agent, rest)
	case "open":
		return "", s.load(agent, rest)
	case "type":
		return "", s.typeText(agent, rest)
	case "key":
		return "", s.pressNamed(agent, rest)
	case "click":
		if !strings.Contains(rest, " ") {
			return number(s.clickOn)
		}
		var x, y int
		if _, err := fmt.Sscan(rest, &x, &y); err != nil {
			return "", errors.New("usage: click ELEMENT, or click X Y")
		}
		return "", s.click(agent, x, y)
	case "scroll":
		notches, err := strconv.ParseFloat(rest, 64)
		if err != nil {
			return "", errors.New("usage: scroll NOTCHES")
		}
		return "", s.scroll(agent, notches)
	}
	return "", fmt.Errorf("unknown command %q", name)
}

func pickSpace(a *app, name string) (*space, error) {
	if name != "" {
		if s := a.find(name); s != nil {
			return s, nil
		}
		return nil, fmt.Errorf("no Space %s", name)
	}
	own := slices.DeleteFunc(a.list(), func(s *space) bool { return s.who() != agent })
	if len(own) == 0 {
		return a.shownSpace(), nil // to look at, as acting there is refused
	}
	if len(own) > 1 {
		return nil, fmt.Errorf("the agent controls %d Spaces, so name one: do @SPACE ...", len(own))
	}
	return own[0], nil
}

func writePNG(path string, frame *image.RGBA) error {
	if frame == nil {
		return errors.New("nothing painted yet")
	}
	file, err := os.Create(path)
	if err != nil {
		return err
	}
	defer file.Close()
	return png.Encode(file, frame)
}

func sendCommand(words []string) error {
	c, err := net.Dial("unix", socketPath())
	if err != nil {
		return fmt.Errorf("is gobird running? %w", err)
	}
	defer c.Close()
	fmt.Fprint(c, strings.Join(words, " "))
	c.(*net.UnixConn).CloseWrite()
	answer, err := io.ReadAll(c)
	if err != nil {
		return err
	}
	out, ok := strings.CutPrefix(string(answer), "ok\n")
	if !ok {
		return errors.New(strings.TrimPrefix(out, "error: "))
	}
	if out == "" {
		out = "ok"
	}
	fmt.Println(out)
	return nil
}
