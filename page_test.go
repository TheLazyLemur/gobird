package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const formPage = `<!doctype html><title>{"wd"}</title><style>body{font:16px sans-serif}</style>
<nav><a href="/next">Next page</a></nav>
<h1>Sign up</h1><p>Tell us <b>who</b> you are.</p>
<label>Name <input id=n value=old></label>
<label><input type=checkbox id=c> I agree</label>
<select id=s><option>Red<option>Green</select>
<input type=password value=hunter2 aria-label=Secret>
<div style="display:none">invisible words</div>
<iframe srcdoc="<button onclick='parent.document.title=&quot;framed&quot;'>Inside</button>" style="height:60px"></iframe>
<div style="height:3000px"></div>
<button onclick="document.title='sent '+n.value+' '+c.checked">Send</button>`

func openForm(t *testing.T) (*app, *space) {
	t.Helper()
	a, _ := newProbe(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, formPage)
	}))
	t.Cleanup(server.Close)
	return a, openSpace(t, a, "form", "default", server.URL)
}

// refOf finds the number that a page's text gives to the element whose line has these words.
func refOf(t *testing.T, page, words string) string {
	t.Helper()
	for line := range strings.Lines(page) {
		if _, rest, ok := strings.Cut(line, "["); ok && strings.Contains(line, words) {
			ref, _, _ := strings.Cut(rest, "]")
			return ref
		}
	}
	t.Fatalf("no element with %q in:\n%s", words, page)
	return ""
}

func TestAgentReadsThePageAsText(t *testing.T) {
	// given
	// ... a page with a form
	a, _ := openForm(t)

	// when
	// ... the agent reads it
	page, err := runCommand(a, "read all")

	// then
	// ... the text and every control are there, without hidden text and passwords
	t.Log("\n" + page)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"heading 1 \"Sign up\"\nTell us who you are.", "who", `link "Next page"`, `"Name"`, "old", `checkbox "I agree"`, "iframe", `button "Send"`} {
		if !strings.Contains(page, want) {
			t.Errorf("lacks %s", want)
		}
	}
	for _, unwanted := range []string{"invisible words", "hunter2"} {
		if strings.Contains(page, unwanted) {
			t.Errorf("has %s", unwanted)
		}
	}
}

func TestAgentActsOnElementsByNumber(t *testing.T) {
	// given
	// ... a form that the agent has read
	a, s := openForm(t)
	page, _ := runCommand(a, "read all")

	// when
	// ... it fills in the form and presses a button far below the visible part
	_, fillErr := runCommand(a, "fill "+refOf(t, page, `"Name"`)+" Dan R")
	_, checkErr := runCommand(a, "click "+refOf(t, page, `"I agree"`))
	_, sendErr := runCommand(a, "click "+refOf(t, page, `"Send"`))

	// then
	// ... the page got all of it
	if fillErr != nil || checkErr != nil || sendErr != nil {
		t.Fatal(fillErr, checkErr, sendErr)
	}
	waitTitle(t, s.tab(), "sent Dan R true")
}

func TestReadShowsOnlyWhatIsVisibleUnlessAskedForAll(t *testing.T) {
	// given
	// ... a page whose last button is far down
	a, _ := openForm(t)

	// when
	// ... the visible part is read, and then all of it
	visible, _ := runCommand(a, "read")
	all, _ := runCommand(a, "read all")

	// then
	// ... only the latter has the button, under numbers that stay the same
	if strings.Contains(visible, `"Send"`) || !strings.Contains(all, `"Send"`) {
		t.Fatalf("visible:\n%s\nall:\n%s", visible, all)
	}
	if refOf(t, visible, `"Name"`) != refOf(t, all, `"Name"`) {
		t.Fatal("the numbers changed")
	}
}

func TestActionOnAnElementThatIsGoneFails(t *testing.T) {
	// given
	// ... a number from a page that has since been left
	a, s := openForm(t)
	page, _ := runCommand(a, "read all")
	ref := refOf(t, page, `"Send"`)
	s.load(agent, s.tab().url()+"another")
	runCommand(a, "wait another")

	// when
	// ... the agent uses it
	_, err := runCommand(a, "click "+ref)

	// then
	// ... it is told to read again
	if err == nil || !strings.Contains(err.Error(), "read") {
		t.Fatal(err)
	}
}

func TestFillSurvivesAFieldThatIsReplacedOnFocus(t *testing.T) {
	// given
	// ... a page that swaps its search field for another when it is first used
	a, _ := newProbe(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><title>{"wd"}</title><div id=d><input aria-label=Search></div><script>
d.firstChild.onfocus=()=>setTimeout(()=>{d.innerHTML='<input aria-label=Search>';d.firstChild.oninput=e=>document.title=e.target.value},30)</script>`)
	}))
	t.Cleanup(server.Close)
	s := openSpace(t, a, "swap", "default", server.URL)
	page, _ := runCommand(a, "read")

	// when
	// ... the agent fills it in
	_, err := runCommand(a, "fill "+refOf(t, page, `"Search"`)+" two words")

	// then
	// ... the text is in the new field
	if err != nil {
		t.Fatal(err)
	}
	waitTitle(t, s.tab(), "two words")
}

func TestFillOnSomethingThatTakesNoTextFails(t *testing.T) {
	// given
	// ... a page with a checkbox
	a, _ := openForm(t)
	page, _ := runCommand(a, "read")

	// when
	// ... the agent tries to write in it
	_, err := runCommand(a, "fill "+refOf(t, page, `"I agree"`)+" words")

	// then
	// ... it is told
	if err == nil {
		t.Fatal("accepted")
	}
}

func TestEnterSubmitsAForm(t *testing.T) {
	// given
	// ... a search form
	a, _ := newProbe(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><title>{"wd"} %s</title><form action=/find><input name=q aria-label=Search></form>`, r.URL.Query().Get("q"))
	}))
	t.Cleanup(server.Close)
	s := openSpace(t, a, "form", "default", server.URL)
	page, _ := runCommand(a, "read")

	// when
	// ... the agent fills it in and presses Enter
	runCommand(a, "fill "+refOf(t, page, `"Search"`)+" ladybird")
	_, err := runCommand(a, "key Enter")

	// then
	// ... the form was sent
	if err != nil {
		t.Fatal(err)
	}
	waitTitle(t, s.tab(), `{"wd"} ladybird`)
}

func TestFillWaitsForAFieldThatComesBackLate(t *testing.T) {
	// given
	// ... a page that takes its search field away at the first use, and brings another a while later
	a, _ := newProbe(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><title>{"wd"}</title><div id=d><input aria-label=Search></div><script>
d.firstChild.onfocus=()=>{d.innerHTML='loading';setTimeout(()=>{d.innerHTML='<input aria-label=Search>';d.firstChild.oninput=e=>document.title=e.target.value},900)}</script>`)
	}))
	t.Cleanup(server.Close)
	s := openSpace(t, a, "late", "default", server.URL)
	page, _ := runCommand(a, "read")

	// when
	// ... the agent fills it in
	_, err := runCommand(a, "fill "+refOf(t, page, `"Search"`)+" two words")

	// then
	// ... the text is in the new field
	if err != nil {
		t.Fatal(err)
	}
	waitTitle(t, s.tab(), "two words")
}
