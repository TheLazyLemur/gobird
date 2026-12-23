package main

import (
	"fmt"
	"image/color"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The page reports what it sees through its title, as the Hub has no message to run a script.
const probePage = `<!doctype html><title>loading</title>
<style>body{margin:0;background:#0a0}#b{position:absolute;left:50px;top:50px;width:200px;height:60px}
#i{position:absolute;left:50px;top:150px;width:300px;height:40px}#tall{height:5000px}</style>
<button id=b>go</button><button id=pop style="position:absolute;left:400px;top:50px;width:100px;height:60px">pop</button><input id=i><div id=tall></div>
<script>
const s={wd:navigator.webdriver,screen:screen.width+'x'+screen.height,focus:document.hasFocus(),outer:outerWidth>=innerWidth&&outerHeight>innerHeight,dpr:devicePixelRatio};
const show=()=>document.title=JSON.stringify(s);
let moves=0;
s.cookie=document.cookie;document.cookie='seen=1;max-age=999';
pop.onclick=()=>open(location.href+'popup');s.opener=!!window.opener;s.path=location.pathname;
addEventListener('mousemove',e=>{moves++;s.move=e.isTrusted&&moves>1});
b.onclick=e=>{s.click=e.isTrusted;s.at=[e.clientX,e.clientY].join();show()};
i.onkeydown=e=>{s.key=e.isTrusted;s.code=e.code};
i.oninput=e=>{s.text=i.value;show()};
addEventListener('scroll',()=>{s.scrolled=scrollY>0;show()});
addEventListener('load',show);
</script>`

func newProbe(t *testing.T) (*app, string) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, probePage)
	}))
	t.Cleanup(server.Close)
	a := newApp(t.TempDir(), screenSize{1440, 900}, &fakeClipboard{})
	a.resize(800, 600, 1)
	t.Cleanup(func() { a.close() })
	return a, server.URL
}

type fakeClipboard struct {
	mu   sync.Mutex
	text string
}

func (c *fakeClipboard) read(answer func(string)) { c.mu.Lock(); defer c.mu.Unlock(); answer(c.text) }
func (c *fakeClipboard) write(text string)        { c.mu.Lock(); defer c.mu.Unlock(); c.text = text }

func openSpace(t *testing.T, a *app, name, profile, url string) *space {
	t.Helper()
	s, err := a.newSpace(name, profile, agent, url)
	if err != nil {
		t.Fatal(err)
	}
	waitTitle(t, s.tab(), `"wd"`)
	return s
}

func startProbe(t *testing.T) *space {
	t.Helper()
	a, url := newProbe(t)
	return openSpace(t, a, "probe", "default", url)
}

func pixel(v *view, x, y int) color.Color {
	if v.frame() == nil {
		return nil
	}
	return v.frame().At(x, y)
}

func waitTitle(t *testing.T, v *view, want string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(v.title(), want) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(v.title(), want) {
		t.Fatalf("title %q never contained %q", v.title(), want)
	}
}

func TestPageSeesAnOrdinaryPersonAtWork(t *testing.T) {
	// given
	// ... a page in a Space that the agent controls
	s := startProbe(t)

	// when
	// ... the agent clicks, types and scrolls
	errs := []error{
		s.click(agent, 100, 80),
		s.click(agent, 100, 170),
		s.typeText(agent, "Hi, Dan!"),
	}
	waitTitle(t, s.tab(), `"text":"Hi, Dan!"`)
	errs = append(errs, s.scroll(agent, 3))
	waitTitle(t, s.tab(), `"scrolled":true`)

	// then
	// ... no automation flag is set and all input is trusted
	for _, want := range []string{`"wd":false`, `"screen":"1440x900"`, `"outer":true`, `"click":true`, `"at":"100,80"`, `"move":true`, `"key":true`} {
		waitTitle(t, s.tab(), want)
	}
	if err := fmt.Sprint(errs); err != "[<nil> <nil> <nil> <nil>]" {
		t.Fatal(err)
	}
}

func TestOnlyTheControllerCanAct(t *testing.T) {
	// given
	// ... a Space that the agent controls
	s := startProbe(t)

	// when
	// ... the human clicks, takes over, and the agent then clicks
	blockedHuman := s.click(human, 100, 80)
	titleAfterBlockedClick := s.tab().title()
	s.toggle()
	blockedAgent := s.click(agent, 100, 80)
	allowedHuman := s.click(human, 120, 90)

	// then
	// ... only the click of whoever had control reached the page
	waitTitle(t, s.tab(), `"at":"120,90"`)
	if blockedHuman == nil || blockedAgent == nil || allowedHuman != nil || strings.Contains(titleAfterBlockedClick, "click") {
		t.Fatal(blockedHuman, blockedAgent, allowedHuman, titleAfterBlockedClick)
	}
}

func TestFrameShowsThePage(t *testing.T) {
	// given
	// ... a page with a green background
	green := color.RGBA{G: 0xaa, A: 0xff}
	s := startProbe(t)

	// when
	// ... its latest frame is read once it has painted
	deadline := time.Now().Add(10 * time.Second)
	for pixel(s.tab(), 700, 500) != green && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}

	// then
	// ... the pixels are green
	if got := pixel(s.tab(), 700, 500); got != green {
		t.Fatalf("pixel = %v", got)
	}
}

func TestPopUpBecomesATabOfItsSpace(t *testing.T) {
	// given
	// ... a page with a button that opens a window
	s := startProbe(t)

	// when
	// ... the agent clicks it
	err := s.click(agent, 450, 80)
	deadline := time.Now().Add(10 * time.Second)
	for len(s.list()) < 2 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}

	// then
	// ... the new page is the active tab, knows its opener, and takes input
	waitTitle(t, s.tab(), `"path":"/popup"`)
	waitTitle(t, s.tab(), `"opener":true`)
	clickErr := s.click(agent, 100, 80)
	waitTitle(t, s.tab(), `"click":true`)
	if err != nil || clickErr != nil || len(s.list()) != 2 {
		t.Fatal(err, clickErr, len(s.list()))
	}
}

func TestSpacesShareLoginsOnlyWithinAProfile(t *testing.T) {
	// given
	// ... a Space whose page has set a cookie
	a, url := newProbe(t)
	openSpace(t, a, "first", "work", url)

	// when
	// ... Spaces with the same and with another profile open that page
	same := openSpace(t, a, "second", "work", url)
	other := openSpace(t, a, "third", "personal", url)

	// then
	// ... only the one with the same profile has the cookie
	waitTitle(t, same.tab(), `"cookie":"seen=1"`)
	waitTitle(t, other.tab(), `"cookie":""`)
}

func TestAgentWorksInASpaceThatIsNotShown(t *testing.T) {
	// given
	// ... the human in one Space, and the agent in another
	a, url := newProbe(t)
	mine := openSpace(t, a, "mine", "work", url)
	mine.toggle()
	theirs := openSpace(t, a, "theirs", "work", url)
	a.show(mine)

	// when
	// ... both click
	errs := fmt.Sprint(mine.click(human, 100, 80), theirs.click(agent, 120, 90))

	// then
	// ... each page got its own click, and the hidden one still has focus
	waitTitle(t, mine.tab(), `"at":"100,80"`)
	waitTitle(t, theirs.tab(), `"at":"120,90"`)
	waitTitle(t, theirs.tab(), `"focus":true`)
	if errs != "<nil> <nil>" {
		t.Fatal(errs)
	}
}

func TestClosingTheLastTabLeavesABlankOne(t *testing.T) {
	// given
	// ... a Space with one tab
	s := startProbe(t)

	// when
	// ... that tab is closed
	err := s.closeTab(agent, 0)

	// then
	// ... the Space has a fresh tab
	if err != nil || len(s.list()) != 1 || strings.Contains(s.tab().title(), "wd") {
		t.Fatal(err, len(s.list()), s.tab().title())
	}
}

func TestProfileNamesCannotLeaveTheProfileDirectory(t *testing.T) {
	// given
	// ... a browser
	a, url := newProbe(t)

	// when
	// ... a Space asks for a profile outside its directory
	_, err := a.newSpace("x", "../elsewhere", agent, url)

	// then
	// ... it is refused
	if err == nil {
		t.Fatal("accepted")
	}
}

func TestCommandWithoutASpaceGoesToTheAgentsOwn(t *testing.T) {
	// given
	// ... a Space of the human and one of the agent
	a, url := newProbe(t)
	openSpace(t, a, "mine", "work", url).toggle()
	theirs := openSpace(t, a, "theirs", "work", url)

	// when
	// ... commands arrive with and without a Space
	_, err := runCommand(a, "click 100 80")
	_, refused := runCommand(a, "@mine click 100 80")

	// then
	// ... the first acts in the agent's Space, and the human's refuses the second
	waitTitle(t, theirs.tab(), `"at":"100,80"`)
	if err != nil || refused == nil {
		t.Fatal(err, refused)
	}
}

func TestTextIsCopiedAndPasted(t *testing.T) {
	// given
	// ... text on the clipboard and a focused text field
	s := startProbe(t)
	clip := s.app.clipboard.(*fakeClipboard)
	clip.write("pässword")
	s.click(agent, 100, 170)

	// when
	// ... it is pasted, more is typed, and all of it is copied
	s.as(agent, (*view).paste)
	waitTitle(t, s.tab(), `"text":"pässword"`)
	s.typeText(agent, "!")
	waitTitle(t, s.tab(), `"text":"pässword!"`)
	s.as(agent, (*view).selectAll)
	s.as(agent, (*view).copy)
	copied := ""
	deadline := time.Now().Add(5 * time.Second)
	for copied != "pässword!" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		clip.read(func(text string) { copied = text })
	}

	// then
	// ... the clipboard has the whole text
	if copied != "pässword!" {
		t.Fatalf("copied %q", copied)
	}
}

func TestPageFollowsTheScaleOfTheScreen(t *testing.T) {
	// given
	// ... a page on an ordinary screen
	s := startProbe(t)

	// when
	// ... the window moves to a screen of twice the density
	s.app.resize(1600, 1200, 2)
	s.load(agent, s.tab().url()+"?again")

	// then
	// ... the page knows, and a click lands at the same place in its own pixels
	waitTitle(t, s.tab(), `"dpr":2`)
	s.click(agent, 200, 160)
	waitTitle(t, s.tab(), `"at":"100,80"`)
}

func TestProfilesOnDiskAreListed(t *testing.T) {
	// given
	// ... Spaces with two profiles
	a, url := newProbe(t)
	openSpace(t, a, "one", "work", url)
	openSpace(t, a, "two", "personal", url)

	// when
	// ... the profiles are listed
	got := a.profiles()

	// then
	// ... both are there, sorted
	if !slices.Equal(got, []string{"personal", "work"}) {
		t.Fatal(got)
	}
}
