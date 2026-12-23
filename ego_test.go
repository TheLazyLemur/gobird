package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// script runs a script with ego's SDK, as gobird nodejs does.
func script(t *testing.T, a *app, code string) string {
	t.Helper()
	t.Setenv("GOBIRD_SOCKET", filepath.Join(a.root, "sock"))
	t.Setenv("EGO_BROWSER_STATE_DIR", filepath.Join(a.root, "state"))
	if _, err := os.Stat(socketPath()); err != nil {
		listener, err := serveAgent(a)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { listener.Close() })
	}
	out, err := scriptCommand(code).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return string(out)
}

func scriptCommand(code string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "nodejs")
	cmd.Env = append(os.Environ(), "GOBIRD_TEST_MAIN=1")
	cmd.Stdin = strings.NewReader(code)
	return cmd
}

func TestMain(m *testing.M) {
	if os.Getenv("GOBIRD_TEST_MAIN") != "" {
		main()
		return
	}
	downloads, _ := os.MkdirTemp("", "gobird-test-downloads")
	os.Setenv("XDG_DOWNLOAD_DIR", downloads) // rather than the person's own
	code := m.Run()
	os.RemoveAll(downloads)
	os.Exit(code)
}

func TestScriptWithEgosSDKWorksOnAPage(t *testing.T) {
	// given
	// ... a page with a form
	a, form := openForm(t)

	// when
	// ... a script opens it in a task space, fills it in and sends it
	out := script(t, a, `const task = await createTaskSpace("buy milk"); const page = task.page("p1");
await page.goto("`+form.tab().url()+`"); await page.fill("#n", "Ada"); await page.click("text=Send");
console.log(await page.title(), "|", (await page.snapshot()).includes('button "Send"'))`)

	// then
	// ... the page got it, and the script reads the page
	if !strings.Contains(out, "sent Ada false | true") {
		t.Fatal(out)
	}
}

func TestPageLabelsLastFromOneScriptToTheNext(t *testing.T) {
	// given
	// ... a script that opened a second page
	a, form := openForm(t)
	script(t, a, `const task = await createTaskSpace("two"); const page = await task.newPage(); await page.goto("`+form.tab().url()+`")`)

	// when
	// ... a script from another shell uses its label
	out := script(t, a, `console.log((await taskSpace("two")).page("p2") && await (await taskSpace("two")).page("p2").title())`)

	// then
	// ... it is that page
	if !strings.Contains(out, `{"wd"}`) {
		t.Fatal(out)
	}
}

func TestScriptCannotWorkInASpaceThatTheHumanTookBack(t *testing.T) {
	// given
	// ... a task space that the human has taken over
	a, _ := newProbe(t)
	script(t, a, `await createTaskSpace("mine")`)
	a.find("mine").toggle()

	// when
	// ... a script goes on in it
	cmd := scriptCommand(`await (await taskSpace("mine")).page("p1").goto("about:blank")`)
	out, err := cmd.CombinedOutput()

	// then
	// ... it is refused
	if err == nil || !strings.Contains(string(out), "with the user") {
		t.Fatal(err, string(out))
	}
}

func TestGuideIsEgosWithTheNameChanged(t *testing.T) {
	// given
	// ... ego's guide and what differs here

	// when
	// ... an agent asks for it
	text := guide()

	// then
	// ... it speaks of gobird only, points at no file that isn't there, and says it is complete
	for _, wrong := range []string{"ego-browser", "references/"} {
		if strings.Contains(text, wrong) {
			t.Errorf("the guide still has %q", wrong)
		}
	}
	for _, right := range []string{"gobird nodejs <<'EOF'", "## What differs in gobird", "[gobird:skill] end of guide"} {
		if !strings.Contains(text, right) {
			t.Errorf("the guide lacks %q", right)
		}
	}
}

func TestScriptPastesWithoutTheClipboardOfTheHuman(t *testing.T) {
	// given
	// ... a page with a field and an editor, and something on the clipboard
	a, _ := newProbe(t)
	s := openPage(t, a, `<textarea id="t"></textarea><div id="e" contenteditable>x</div>`)
	clip := s.app.clipboard.(*fakeClipboard)
	clip.write("mine")

	// when
	// ... a script pastes text, and then a table
	out := script(t, a, `const page = (await createTaskSpace("paste")).page("p1"); await page.goto("`+s.tab().url()+`");
		await page.focus("#t"); await page.keyboard.paste("a\tb\nc"); await page.focus("#e");
		await page.keyboard.paste({ text: "cell", html: "<table><tr><td>cell</td></tr></table>" });
		console.log(JSON.stringify(await page.evaluate(() => [t.value, !!e.querySelector("table")])))`)

	// then
	// ... both are there, and the clipboard is as it was
	if !strings.Contains(out, `["a\tb\nc",true]`) {
		t.Errorf("pasted: %s", out)
	}
	clip.read(func(text string) {
		if text != "mine" {
			t.Errorf("the clipboard has %q", text)
		}
	})
}

func TestScriptHearsTheConsoleWhenItAsks(t *testing.T) {
	// given
	// ... a page
	a, _ := newProbe(t)
	s := openPage(t, a, `<p>quiet</p>`)

	// when
	// ... it writes to its console before and after a script asks to hear it
	out := script(t, a, `const page = (await createTaskSpace("console")).page("p1"); await page.goto("`+s.tab().url()+`");
		await page.evaluate(() => console.log("before")); await page.waitForTimeout(50);
		await page.cdp("egoAutomated.disable"); await page.evaluate(() => console.warn("after", 7)); await page.waitForTimeout(150);
		for (const e of await page.events()) if (e.method === "Runtime.consoleAPICalled") console.log(e.params.type, JSON.stringify(e.params.args.map(a => a.value)))`)

	// then
	// ... it hears only what came after
	if !strings.Contains(out, `warning ["after",7]`) || strings.Contains(out, "before") {
		t.Errorf("heard: %s", out)
	}
}

func TestPageThatHangsComesBack(t *testing.T) {
	// given
	// ... a page
	a, _ := newProbe(t)
	s := openPage(t, a, `<p>alive</p>`)

	// when
	// ... a script runs code in it that never ends
	out := script(t, a, `process.env.EGO_BROWSER_RESPONSE_TIMEOUT_MS = "2000";
		const page = (await createTaskSpace("hang")).page("p1"); await page.goto("`+s.tab().url()+`");
		try { await page.evaluate(() => { for (;;); }) } catch (e) { console.log(e.code, e.executionStopped) }
		console.log(await page.evaluate(() => document.body.innerText))`)

	// then
	// ... it hears so, and the page works again
	if !strings.Contains(out, "EGO_PAGE_EVALUATION_TIMED_OUT true") || !strings.Contains(out, "alive") {
		t.Errorf("after the endless code: %s", out)
	}
}
