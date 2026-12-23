package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"
)

func openPage(t *testing.T, a *app, html string) *space {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><title>{"wd"}</title>`+html)
	}))
	t.Cleanup(server.Close)
	return openSpace(t, a, "page", "default", server.URL)
}

func evaluate(t *testing.T, s *space, code string) string {
	t.Helper()
	got, err := s.tab().run(code, codeOptions{byValue: true, wait: true})
	if err != nil {
		t.Fatal(err)
	}
	return string(got)
}

func TestCodeRunsInThePageAndReturnsItsValue(t *testing.T) {
	// given
	// ... a page with a variable
	a, _ := newProbe(t)
	s := openPage(t, a, `<script>var answer={list:[1,"two",null]}</script>`)

	// when
	// ... code runs in it that waits for a promise
	got := evaluate(t, s, "(async()=>{await new Promise(r=>setTimeout(r,50));return answer})()")

	// then
	// ... its value comes back
	if got != `{"result":{"type":"object","value":{"list":[1,"two",null]}}}` {
		t.Fatal(got)
	}
}

func TestErrorsOfPageCodeComeBack(t *testing.T) {
	// given
	// ... a page
	a, _ := newProbe(t)
	s := openPage(t, a, `x`)

	// when
	// ... code throws, at once and later
	now := evaluate(t, s, "(()=>{throw new Error('oh no')})()")
	later := evaluate(t, s, "Promise.reject(new Error('oh well'))")

	// then
	// ... both say why
	if !strings.Contains(now, "oh no") || !strings.Contains(later, "oh well") || !strings.Contains(later, "exceptionDetails") {
		t.Fatal(now, "/", later)
	}
}

func TestPageCannotTellThatCodeRanInIt(t *testing.T) {
	// given
	// ... a page that sets traps for DevTools: a getter on a logged object, and a list of its globals
	a, _ := newProbe(t)
	s := openPage(t, a, `<script>
var before=Object.getOwnPropertyNames(window).length, trapped=0
setInterval(()=>{const e=new Error;Object.defineProperty(e,'stack',{get(){trapped++}});const d=document.createElement('i');Object.defineProperty(d,'id',{get(){trapped++}});console.log(e,d)},20)
setInterval(()=>{const t=performance.now();debugger;if(performance.now()-t>100)trapped++},20)</script>`)
	evaluate(t, s, "1")

	// when
	// ... code runs in it for a while
	got := evaluate(t, s, "(async()=>{await new Promise(r=>setTimeout(r,300));return [trapped,navigator.webdriver,Object.getOwnPropertyNames(window).length-before]})()")

	// then
	// ... no trap has sprung, and there is no new global
	if got != `{"result":{"type":"object","value":[0,false,0]}}` {
		t.Fatal(got)
	}
}

func TestCodeStopsWhenThePageIsLeft(t *testing.T) {
	// given
	// ... code that never ends in a page
	a, url := newProbe(t)
	s := openPage(t, a, `x`)
	ended := make(chan error, 1)
	go func() {
		_, err := s.tab().run("new Promise(()=>{})", codeOptions{wait: true})
		ended <- err
	}()
	time.Sleep(300 * time.Millisecond)

	// when
	// ... the tab goes elsewhere
	s.load(agent, url)

	// then
	// ... the code is given up, and code runs in the new page
	if err := <-ended; err != errLeft {
		t.Fatal(err)
	}
	if got := evaluate(t, s, "1+1"); !strings.Contains(got, `"value":2`) {
		t.Fatal(got)
	}
}

func TestDevToolsAreClosedToOtherPrograms(t *testing.T) {
	// given
	// ... a running engine
	s := startProbe(t)
	address := s.hub.tools.conn.RemoteAddr().String()

	// when
	// ... another program connects to its DevTools
	c, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err = c.Read(make([]byte, 1))

	// then
	// ... it is turned away, while we can still run code
	if err != io.EOF && !errors.Is(err, syscall.ECONNRESET) {
		t.Fatal(err)
	}
	if got := evaluate(t, s, "1+1"); !strings.Contains(got, `"value":2`) {
		t.Fatal(got)
	}
}
