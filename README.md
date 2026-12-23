# gobird

A Linux browser that you share with your AI agent.

I use [ego lite](https://github.com/citrolabs/ego-lite) on my Mac and wanted the same thing on Linux, where it doesn't exist. So this is my take on it: a small browser window written in Go, with [Ladybird](https://ladybird.org) doing the actual web page part.

You get one window with several Spaces. Each Space has its own tabs and uses a profile, so work and personal logins stay apart. Either you or the agent controls a Space. While the agent has it, the page glows blue and your clicks don't go through. Press F8 to take over whenever you like, for example to sign in to something.

The agent works through the command line:

```
$ gobird do new shopping default
$ gobird do @shopping open https://en.wikipedia.org
$ gobird do @shopping read
[25] searchbox "Search Wikipedia"
[213] button "Search"
$ gobird do @shopping fill 25 "Ladybird browser"
$ gobird do @shopping key Enter
```

`gobird -h` lists the rest.

## Before you try it

This is an early prototype. It works well enough that I use it, but expect rough edges.

- It speaks Ladybird's internal protocol, which changes between releases. This version is for Ladybird **2026.52.0**, and another release will probably break it.
- Dropdowns, downloads, file pickers and page dialogs don't work yet, and the agent can't read inside iframes.
- Your Spaces and tabs are gone after a restart. Logins are kept.
- Any program running as your user can drive it, with whatever you're signed in to.

## Running it

You need Go 1.26 or newer, Ladybird installed in `/opt/ladybird` (which is where its Ubuntu package puts it), and [Gio's Linux packages](https://gioui.org/doc/install/linux).

```
go build
./gobird https://ladybird.org
```

`go test ./...` runs the tests against the real engine, so Ladybird has to be installed for those too.

## Licence

BSD 2-Clause, see [LICENSE](LICENSE), the same as Ladybird. The files in `protocol/` come from Ladybird and keep [its copyright notice](protocol/LICENSE).

This isn't affiliated with Ladybird or ego lite.
