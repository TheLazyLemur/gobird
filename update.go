package main

import (
	"embed"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const builtFor = "2026.52.0" // the version of Ladybird that protocol/ is from

//go:embed *.go
var ownSource embed.FS

var versionNumber = regexp.MustCompile(`\d{4}\.\d+\.\d+`)

// matchEngine takes the protocol of the installed Ladybird, as that is another in each version. The numbers of messages
// follow from it. What we send in them does not, so it says which of those that we use have changed.
func matchEngine() (problem string) {
	out, _ := exec.Command("/opt/ladybird/bin/ladybird", "--version").Output()
	installed := versionNumber.FindString(string(out))
	if installed == "" || installed == builtFor {
		return ""
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return err.Error()
	}
	sources := map[string]string{}
	for _, name := range []string{"HubServer.ipc", "HubClient.ipc"} {
		path := filepath.Join(cache, "gobird", "protocol-"+installed, name)
		data, err := os.ReadFile(path)
		if err != nil {
			if data, err = fetchText("https://raw.githubusercontent.com/LadybirdBrowser/ladybird/" + installed + "/Services/Hub/" + name); err == nil {
				err = errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, data, 0o600))
			}
		}
		if err != nil {
			return fmt.Sprintf("Ladybird is now %s, and its protocol could not be fetched: %v", installed, err)
		}
		sources[name] = string(data)
	}
	server, client := parseProtocol("HubServer", sources["HubServer.ipc"]), parseProtocol("HubClient", sources["HubClient.ipc"])
	if len(server.ids) < 50 || len(client.ids) < 50 {
		return fmt.Sprintf("the protocol of Ladybird %s is in a form that gobird does not know", installed)
	}
	changed := append(changedMessages(serverSource, sources["HubServer.ipc"]), changedMessages(clientSource, sources["HubClient.ipc"])...)
	toHub, fromHub = server, client
	log.Printf("using the protocol of Ladybird %s rather than %s", installed, builtFor)
	if len(changed) > 0 {
		return fmt.Sprintf("Ladybird %s changed what gobird uses, so some things may not work: %s", installed, strings.Join(changed, ", "))
	}
	return ""
}

func fetchText(url string) ([]byte, error) {
	client := http.Client{Timeout: 15 * time.Second}
	r, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return nil, errors.New(r.Status)
	}
	return io.ReadAll(io.LimitReader(r.Body, 1<<20))
}

// changedMessages lists the messages in our own source that are gone or have other fields, or fields whose structs do.
func changedMessages(ours, theirs string) []string {
	files, _ := ownSource.ReadDir(".")
	var source strings.Builder
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), "_test.go") {
			data, _ := ownSource.ReadFile(f.Name())
			source.Write(data)
		}
	}
	old, new := definitions(ours), definitions(theirs)
	var changed []string
	for name, line := range old {
		if !strings.Contains(source.String(), `"`+name+`"`) {
			continue
		}
		differs := new[name] != line
		for kind, fields := range old {
			if short := kind[strings.LastIndex(kind, ":")+1:]; strings.HasPrefix(kind, "struct ") && regexp.MustCompile(`\b`+short+`\b`).MatchString(line) {
				differs = differs || new[kind] != fields
			}
		}
		if differs {
			changed = append(changed, name)
		}
	}
	slices.Sort(changed)
	return changed
}

var structBlock = regexp.MustCompile(`(?s)(struct [\w:]+) \{(.*?)\n\}`)

func definitions(source string) map[string]string {
	all := map[string]string{}
	for line := range strings.Lines(source) {
		if m := messageLine.FindStringSubmatch(line); m != nil {
			all[m[1]] = strings.TrimSpace(line)
		}
	}
	for _, m := range structBlock.FindAllStringSubmatch(source, -1) {
		all[m[1]] = m[2]
	}
	return all
}
