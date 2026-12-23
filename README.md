# gobird

A Linux browser that you share with your AI agent.

I use [ego lite](https://github.com/citrolabs/ego-lite) on my Mac and wanted the same thing on Linux, where it doesn't exist. So this is my take on it: a small browser window written in Go, with [Ladybird](https://ladybird.org) doing the actual web page part.

You get one window with several Spaces. Each Space has its own tabs and uses a profile, so work and personal logins stay apart. Either you or the agent controls a Space. While the agent has it, the page glows blue and your clicks don't go through. Press F8 to take over whenever you like, for example to sign in to something.

The agent works by writing JavaScript, with ego lite's own open source SDK. So ego's guide applies almost word for word, with `gobird` in place of `ego-browser`:

```
$ gobird nodejs <<'EOF'
const task = await createTaskSpace("read about ladybirds");
const page = task.page("p1");
await page.goto("https://en.wikipedia.org/wiki/Ladybird_(browser)");
console.log(await page.snapshot());
EOF
```

`gobird skill` prints that guide, for your agent to read. For quick things there are also single commands, such as `gobird do read` and `gobird do click 25`; `gobird -h` lists them.

## Before you try it

This is an early prototype. It works well enough that I use it, but expect rough edges.

- It speaks Ladybird's internal protocol, which changes between releases. This version is for Ladybird **2026.52.0**. With another release it fetches that release's protocol files from GitHub and warns you about what changed, which may or may not be enough.
- It passes 82 of the 93 tests that ego runs against its own browser. `gobird skill` lists the known gaps at the end.
- To reach iframes from other sites, it loads a small extension of its own into the engine ([`extension/`](extension)), with access to every page. It isn't installed in your profile, and only gobird can talk to it.
- Any program running as your user can drive it, with whatever you're signed in to.

## Running it

You need Go 1.26 or newer, Ladybird installed in `/opt/ladybird` (which is where its Ubuntu package puts it), Node.js for the scripts, and [Gio's Linux packages](https://gioui.org/doc/install/linux).

```
go build
./gobird https://ladybird.org
```

`go test ./...` runs the tests against the real engine, so Ladybird has to be installed for those too.

## Licence

BSD 2-Clause, see [LICENSE](LICENSE), the same as Ladybird. The files in `protocol/` come from Ladybird and keep [its copyright notice](protocol/LICENSE). The Inter font in `fonts/` is under [its own open licence](fonts/LICENSE). The SDK and guide in `ego/` come from [ego lite](https://github.com/citrolabs/ego-lite) and are under [its MIT licence](ego/LICENSE).

This isn't affiliated with Ladybird or ego lite.
