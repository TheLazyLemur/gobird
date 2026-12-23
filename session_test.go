package main

import (
	"strings"
	"testing"
	"time"
)

func TestSpacesAndTabsComeBackAfterARestart(t *testing.T) {
	// given
	// ... two Spaces, one with two tabs
	a, url := newProbe(t)
	openSpace(t, a, "first", "default", url)
	second := openSpace(t, a, "second one", "work", url)
	if err := second.newTab(agent, url+"/other"); err != nil {
		t.Fatal(err)
	}
	waitTitle(t, second.tab(), `"wd"`)
	second.toggle()
	a.show(second)
	if err := a.save(); err != nil {
		t.Fatal(err)
	}
	a.close()

	// when
	// ... the browser starts again
	b := newApp(a.root, a.screen, &fakeClipboard{})
	b.resize(800, 600, 1)
	t.Cleanup(func() { b.close() })
	found, err := b.restore()

	// then
	// ... they are as they were
	if !found || err != nil {
		t.Fatal(found, err)
	}
	s := b.find("second one")
	waitTitle(t, s.tab(), `"wd"`)
	if len(b.list()) != 2 || b.shownSpace() != s || s.profile != "work" || s.who() != human || len(s.list()) != 2 || !strings.HasSuffix(s.tab().url(), "/other") {
		t.Fatal(b.list(), s.who(), s.tab().url())
	}
}

func TestWaitTakesASecondsLimit(t *testing.T) {
	// given
	// ... a page on which nothing comes
	a, _ := newProbe(t)
	openPage(t, a, `x`)

	// when
	// ... the agent waits a second for it
	start := time.Now()
	_, err := runCommand(a, "wait 1s something")

	// then
	// ... it gives up after that second
	if took := time.Since(start); err == nil || took > 3*time.Second {
		t.Fatal(err, took)
	}
}

func TestAgentHandsBackAndClosesItsSpaces(t *testing.T) {
	// given
	// ... two Spaces of the agent
	a, url := newProbe(t)
	first := openSpace(t, a, "first", "default", url)
	openSpace(t, a, "second", "default", url)

	// when
	// ... it hands back one and closes the other
	command(t, a, "@first give")
	command(t, a, "@second close")

	// then
	// ... the human has the first, and the second is gone
	if first.who() != human || len(a.list()) != 1 {
		t.Fatal(first.who(), a.list())
	}
}

func TestZoomKeepsTheAgentsAim(t *testing.T) {
	// given
	// ... a zoomed page
	a, form := openForm(t)
	form.tab().zoom(1)
	form.tab().zoom(1)
	time.Sleep(300 * time.Millisecond)

	// when
	// ... the agent clicks a button far down
	command(t, a, "click "+refOf(t, command(t, a, "read all"), "Send"))

	// then
	// ... it hits
	waitTitle(t, form.tab(), "sent old")
}

func TestWordsAreFoundInThePage(t *testing.T) {
	// given
	// ... a page with a word three times
	a, _ := newProbe(t)
	s := openPage(t, a, `<p>egg, Egg and egg</p>`)

	// when
	// ... the human looks for it
	s.tab().search("egg")
	for end := time.Now().Add(3 * time.Second); s.tab().matches() != [2]int{1, 3} && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}

	// then
	// ... the first of three is shown
	if got := s.tab().matches(); got != [2]int{1, 3} {
		t.Fatal(got)
	}
}
