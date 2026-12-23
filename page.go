package main

import (
	"crypto/rand"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

//go:embed page.js
var pageSource string

// pageName is what page.js is called in pages. They can use a constant of the console only if they know its name.
var pageName = "_" + strings.ToLower(rand.Text())

var (
	errLeft    = errors.New("Execution context was destroyed.")
	errGone    = errors.New("page.js is not in the page")
	errRefused = errors.New("")
)

type codeOptions struct {
	byValue, wait, plain bool
	group                string
}

// run runs an expression in the page, in which GB is what page.js returned, and gives its result as JSON.
func (v *view) run(expression string, o codeOptions) (json.RawMessage, error) {
	var left chan struct{}
	var call int
	var answer string
	for first := true; ; first = false {
		v.mu.Lock()
		document, loading := v.document, v.loading
		left = v.left
		v.mu.Unlock()
		if loading && first { // code would be lost with the page that is about to go
			select {
			case <-left:
			case <-time.After(time.Second):
			}
			continue
		}
		v.evaluating.Lock()
		err := v.prepare(document, left)
		if err == nil {
			v.calls++
			call = v.calls
			options := fmt.Sprintf("{byValue:%t,wait:%t,plain:%t,group:%s}", o.byValue, o.wait, o.plain, quote(o.group))
			answer, err = v.exchange(call, fmt.Sprintf("run(%d,%s,()=>(%s\n))", call, options, strings.ReplaceAll(expression, "GB.", pageName+".")), left)
			if err == nil {
				v.evaluating.Unlock()
				break
			}
			if err == errLeft {
				v.evaluating.Unlock()
				return nil, err
			}
		} else if err == errLeft {
			err = errGone
		}
		if err == errGone { // nothing has run, so it can in the next document
			v.prepared = 0
		}
		v.evaluating.Unlock()
		if err != errGone {
			return nil, err
		}
	}

	var err error
	pause := time.Duration(0)        // the first time, as the code may be about to leave the page
	for err == nil && answer == "" { // it is a promise
		select {
		case <-left:
			return nil, errLeft
		case <-time.After(pause):
		}
		pause = min(2*pause+2*time.Millisecond, 100*time.Millisecond)
		v.evaluating.Lock()
		answer, err = v.exchange(call, fmt.Sprintf("fetch(%d)", call), left)
		v.evaluating.Unlock()
		if err == errGone {
			err = errLeft
		}
	}
	if err != nil {
		return nil, err
	}
	var r struct {
		Refused string
		Plain   json.RawMessage
	}
	if json.Unmarshal([]byte(answer), &r); r.Refused != "" {
		return nil, fmt.Errorf("%w%s", errRefused, r.Refused)
	}
	if o.plain {
		if strings.Contains(answer, `"exceptionDetails"`) && r.Plain == nil {
			return nil, errors.New(answer)
		}
		return r.Plain, nil
	}
	return json.RawMessage(answer), nil
}

// ask calls a function of page.js, again if the page changes meanwhile.
func (v *view) ask(out any, expression string, values ...any) error {
	parts := strings.Split(expression, "%s")
	var code strings.Builder
	for i, part := range parts {
		code.WriteString(part)
		if i < len(values) {
			data, err := json.Marshal(values[i])
			if err != nil {
				return err
			}
			code.Write(data)
		}
	}
	data, err := v.run(code.String(), codeOptions{plain: true})
	for i := 0; err == errLeft && i < 5; i++ {
		data, err = v.run(code.String(), codeOptions{plain: true})
	}
	if err != nil || out == nil || len(data) == 0 {
		return err
	}
	return json.Unmarshal(data, out)
}

// needsDocument matches code that fails while a page has no elements yet. The engine shows the first 1.4 kB of a page only
// once it has them all, or the page ends.
var needsDocument = regexp.MustCompile(`document\.(documentElement|body|head|querySelector|getElement)`)

// begun waits for the first elements of a page, if the code needs them.
func (v *view) begun(code string) {
	if v.inner != nil || !needsDocument.MatchString(code) {
		return
	}
	v.mu.Lock()
	document := v.document
	v.mu.Unlock()
	v.evaluating.Lock()
	seen := v.prepared == document+1 && !v.empty
	v.evaluating.Unlock()
	if seen {
		return
	}
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		var there bool
		if err := v.ask(&there, "!!document.documentElement"); err != nil || there {
			break
		}
	}
	v.evaluating.Lock()
	v.empty = false
	v.evaluating.Unlock()
}

func quote(s string) string { data, _ := json.Marshal(s); return string(data) }

// prepare puts page.js in a new document. A console can be that of the previous one for a moment, so it tries again.
func (v *view) prepare(document int, left chan struct{}) error {
	if v.inner != nil {
		return v.prepareInner()
	}
	if v.prepared == document+1 {
		return nil
	}
	base := (document + 1) * 1_000_000
	there := fmt.Sprintf("base %d", base) // and not that of the document before
	empty := there + " but empty"         // which it is for a moment, and scripts do not expect that
	state := "+(document.documentElement?'':' but empty')"
	code := fmt.Sprintf("typeof %s==='undefined'?0:'base '+%s.base%s", pageName, pageName, state)
	install := fmt.Sprintf("const %s=%s;'%s'%s", pageName, strings.Replace(strings.TrimSpace(pageSource), "})(BASE)", fmt.Sprintf("})(%d)", base), 1), there, state)
	start, pause := time.Now(), 25*time.Millisecond
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); {
		if pause = 2 * pause; pause > 300*time.Millisecond { // it is stuck on a page that went away as we came
			v.watcher, pause = "", 50*time.Millisecond
		}
		if v.watcher == "" {
			watcher, err := v.hub.tools.watch(v.id)
			if err != nil {
				return err
			}
			v.watcher = watcher
		}
		console, results := v.hub.tools.console(v.watcher)
		if console == "" {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		drain(results)
		// Defining it twice is an error, and those get no answer, so asking whether it is there follows.
		for _, text := range []string{install, code} {
			if err := v.hub.tools.post(console, map[string]any{"type": "evaluateJSAsync", "text": text}); err != nil {
				return err
			}
			select {
			case answer := <-results:
				if answer == empty && time.Since(start) < 40*time.Millisecond {
					time.Sleep(5 * time.Millisecond)
				} else if answer == there || answer == empty {
					v.prepared, v.empty = document+1, answer == empty
					return nil
				}
			case <-left:
				return errLeft
			case <-time.After(pause):
			}
		}
	}
	return errors.New("the page does not answer")
}

func drain(c chan string) {
	for {
		select {
		case <-c:
		default:
			return
		}
	}
}

// exchange sends code that answers with its number. The engine keeps one place for an answer, so if another
// came in it, the code has run and its own answer can be fetched.
func (v *view) exchange(call int, code string, left chan struct{}) (string, error) {
	if v.inner != nil {
		return v.exchangeInner(code)
	}
	console, results := v.hub.tools.console(v.watcher)
	send := func(text string) error {
		text = fmt.Sprintf("typeof %s==='undefined'?'gone ':%s.%s", pageName, pageName, text)
		return v.hub.tools.post(console, map[string]any{"type": "evaluateJSAsync", "text": text})
	}
	if err := send(code); err != nil {
		return "", err
	}
	fetch := fmt.Sprintf("fetch(%d)", call)
	pause := 50 * time.Millisecond // as code that does not parse gets no answer, nor does any if the page goes away
	unsure := time.NewTimer(pause)
	defer unsure.Stop()
	for {
		select {
		case <-unsure.C:
			pause = min(2*pause, time.Second)
			unsure.Reset(pause)
			if now, _ := v.hub.tools.console(v.watcher); now != console { // it went to a page that is gone
				return "", errGone
			}
			if err := send(fetch); err != nil {
				return "", err
			}
		case text := <-results:
			number, answer, _ := strings.Cut(text, " ")
			if number == fmt.Sprint(call) {
				return answer, nil
			}
			if number == "gone" {
				return "", errGone
			}
			if err := send(fetch); err != nil {
				return "", err
			}
		case <-left:
			return "", errLeft
		case <-v.hub.done:
			return "", errors.New("the engine ended")
		}
	}
}
