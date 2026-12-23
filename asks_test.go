package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func command(t *testing.T, a *app, line string) string {
	t.Helper()
	out, err := runCommand(a, line)
	if err != nil {
		t.Fatalf("%s: %v", line, err)
	}
	return out
}

func waitAsk(t *testing.T, s *space, kind string) *ask {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		for _, q := range s.tab().pending() {
			if q.kind == kind {
				return q
			}
		}
	}
	t.Fatalf("the page asked no %s", kind)
	return nil
}

func TestAgentAnswersADialog(t *testing.T) {
	// given
	// ... a page that asks for a name
	a, _ := newProbe(t)
	s := openPage(t, a, `<button onclick="document.title='got '+prompt('Your name?','x')">Ask</button>`)
	command(t, a, "click "+refOf(t, command(t, a, "read"), "Ask"))
	waitAsk(t, s, "prompt")

	// when
	// ... the agent reads the page and answers
	page := command(t, a, "read")
	command(t, a, "dialog ok Ada")

	// then
	// ... it was told of the question, and the page has the answer
	if !strings.Contains(page, `prompt "Your name?"`) {
		t.Fatal(page)
	}
	waitTitle(t, s.tab(), "got Ada")
}

func TestAgentChoosesFromADropdown(t *testing.T) {
	// given
	// ... a page with a dropdown
	a, _ := newProbe(t)
	s := openPage(t, a, `<select aria-label=Colour onchange="document.title='chose '+value"><option>Red<option>Green</select>`)

	// when
	// ... the agent picks from it
	command(t, a, "select "+refOf(t, command(t, a, "read"), "Colour")+" Green")

	// then
	// ... the page has the choice
	waitTitle(t, s.tab(), "chose Green")
}

func TestAgentUploadsAFile(t *testing.T) {
	// given
	// ... a page that wants a file
	a, _ := newProbe(t)
	s := openPage(t, a, `<input type=file aria-label=File onchange="files[0].text().then(x=>document.title=files[0].name+' '+x)">`)
	path := filepath.Join(t.TempDir(), "my notes.txt")
	os.WriteFile(path, []byte("hello"), 0o600)

	// when
	// ... the agent gives it one
	command(t, a, "upload "+path)

	// then
	// ... the page can read it
	waitTitle(t, s.tab(), "my notes.txt hello")
}

func TestPermissionGoesToTheHumanAndThenBackToTheAgent(t *testing.T) {
	// given
	// ... a page in which the agent clicks something that needs a permission
	a, _ := newProbe(t)
	s := openPage(t, a, `<button onclick="Notification.requestPermission().then(x=>document.title=x)">Where</button>`)
	command(t, a, "click "+refOf(t, command(t, a, "read"), "Where"))
	q := waitAsk(t, s, "permission")
	time.Sleep(100 * time.Millisecond)

	// when
	// ... the human refuses it
	asked := s.who()
	if err := s.answer(human, q, answer{}); err != nil {
		t.Fatal(err)
	}
	waitTitle(t, s.tab(), "de")

	// then
	// ... the human had control only for that
	if asked != human || s.who() != agent {
		t.Fatal(asked, s.who())
	}
}

func TestDownloadsAreListed(t *testing.T) {
	// given
	// ... a page with something to download
	a, _ := newProbe(t)
	openPage(t, a, `<a download="gobird-test.txt" href="/file">Get it</a>`)

	// when
	// ... the agent clicks it
	command(t, a, "click "+refOf(t, command(t, a, "read"), "Get it"))
	out := ""
	for end := time.Now().Add(5 * time.Second); !strings.Contains(out, "completed") && time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		out = command(t, a, "downloads")
	}

	// then
	// ... its file is there
	_, path, _ := strings.Cut(out, " ")
	defer os.Remove(path)
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), "Get it") {
		t.Fatal(out)
	}
}

func TestRightClickAsksForAMenu(t *testing.T) {
	// given
	// ... a page with a link under the human's mouse
	a, _ := newProbe(t)
	s := openPage(t, a, `<a href="/there" style="position:fixed;left:0;top:0;width:200px;height:200px">Link</a>`)
	s.toggle()

	// when
	// ... they click with the right button
	s.mouse(human, mouseEvent{kind: mouseMove, x: 50, y: 50})
	s.mouse(human, mouseEvent{kind: mouseDown, x: 50, y: 50, button: 2, buttons: 2, clicks: 1})
	s.mouse(human, mouseEvent{kind: mouseUp, x: 50, y: 50, button: 2, clicks: 1})

	// then
	// ... the menu is for the link
	if q := waitAsk(t, s, "menu"); !strings.HasSuffix(q.value, "/there") {
		t.Fatal(q)
	}
}

func TestAgentUploadsWithAButtonThatOpensAFilePicker(t *testing.T) {
	// given
	// ... a page with a button for its hidden file input
	a, _ := newProbe(t)
	s := openPage(t, a, `<input type=file id=f hidden onchange="document.title='has '+files[0].name"><button onclick="f.click()">Attach</button>`)
	path := filepath.Join(t.TempDir(), "notes.txt")
	os.WriteFile(path, []byte("hello"), 0o600)

	// when
	// ... the agent names that button
	command(t, a, "upload "+refOf(t, command(t, a, "read"), "Attach")+" "+path)

	// then
	// ... the page has the file
	waitTitle(t, s.tab(), "has notes.txt")
}
