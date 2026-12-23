package main

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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

func TestScriptClicksInAnIframeFarDownThePage(t *testing.T) {
	// given
	// ... a page with a button in an iframe below what shows
	a, _ := newProbe(t)
	s := openPage(t, a, `<div style="height:3000px"></div><iframe srcdoc="<button onclick='parent.document.title=&quot;framed&quot;'>Inside</button>"></iframe>`)

	// when
	// ... a script clicks it
	out := script(t, a, `const page = (await createTaskSpace("frames")).page("p1"); await page.goto("`+s.tab().url()+`");
		await page.click("loc=role:button[name='Inside']"); console.log(await page.title())`)

	// then
	// ... the click lands
	if !strings.Contains(out, "framed") {
		t.Fatalf("title after the click: %q", out)
	}
}

func TestScriptWorksInAnIframeOfAnotherSite(t *testing.T) {
	// given
	// ... a page with a form of another site far down, as payment forms are
	a, _ := newProbe(t)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<input id="card" aria-label="Card number"><button onclick="document.querySelector('p').textContent='paid '+card.value+' '+event.isTrusted">Pay</button><p></p>`)
	}))
	defer other.Close()
	s := openPage(t, a, `<h1>Shop</h1><div style="height:2000px"></div><iframe style="margin:30px;border:5px solid" src="`+strings.Replace(other.URL, "127.0.0.1", "localhost", 1)+`"></iframe>`)

	// when
	// ... a script reads the page, fills in the form and sends it
	out := script(t, a, `const page = (await createTaskSpace("shop")).page("p1"); await page.goto("`+s.tab().url()+`");
		console.log(await page.snapshot({ scope: "full_page" }));
		await page.fill("loc=css:#card", "4242"); await page.click("loc=role:button[name='Pay']");
		const text = await page.snapshot({ scope: "full_page" }); console.log(text);
		console.log("alone:", (await page.snapshot({ scope: "subtree", root: "@" + text.match(/button "Pay" \[ref=(\d+)/)[1] })).split("\n").slice(-1)[0].trim())`)

	// then
	// ... the form was in the text, took real input, and part of it can be read alone
	for _, wanted := range []string{"Shop", `textbox "Card number"`, "paid 4242 true", `alone: button "Pay"`} {
		if !strings.Contains(out, wanted) {
			t.Errorf("no %q in:\n%s", wanted, out)
		}
	}
}

func TestScriptWaitsForAPageThatComesInParts(t *testing.T) {
	// given
	// ... a small page of which the end takes a while
	a, _ := newProbe(t)
	s := openPage(t, a, `<p>first</p>`)
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<!doctype html><h1>Parts</h1>`)
		w.(http.Flusher).Flush()
		time.Sleep(700 * time.Millisecond)
	}))
	defer slow.Close()

	// when
	// ... a script reads it as soon as it is there
	out := script(t, a, `const page = (await createTaskSpace("parts")).page("p1"); await page.goto("`+s.tab().url()+`");
		await page.goto("`+slow.URL+`", { waitUntil: "commit" }); console.log(await page.evaluate(() => document.querySelector("h1").textContent))`)

	// then
	// ... it gets the text rather than an error
	if !strings.Contains(out, "Parts") {
		t.Errorf("read: %s", out)
	}
}

func TestTabHasTheIconOfItsSite(t *testing.T) {
	// given
	// ... a site with a red icon
	a, _ := newProbe(t)
	red := image.NewRGBA(image.Rect(0, 0, 16, 16))
	draw.Draw(red, red.Rect, image.NewUniform(color.RGBA{200, 10, 20, 255}), image.Point{}, draw.Src)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/icon.png" {
			w.Header().Set("Content-Type", "image/png")
			png.Encode(w, red)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, `<link rel="icon" href="/icon.png"><p>red</p>`)
	}))
	defer site.Close()
	s := openPage(t, a, `<p>none</p>`)

	// when
	// ... it opens
	s.load(agent, site.URL)
	for end := time.Now().Add(5 * time.Second); s.tab().icon() == nil && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}

	// then
	// ... the tab has the icon in its own colours
	if s.tab().icon() == nil {
		t.Fatal("no icon")
	}
	if r, g, b, _ := s.tab().icon().At(1, 1).RGBA(); r>>8 != 200 || g>>8 != 10 || b>>8 != 20 {
		t.Errorf("the icon is %d %d %d", r>>8, g>>8, b>>8)
	}
}
