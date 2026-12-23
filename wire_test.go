package main

import (
	"bytes"
	"net"
	"os"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

func TestMessageIDsCountRepliesOfSynchronousMessages(t *testing.T) {
	// given
	// ... an endpoint whose first message is synchronous
	source := "struct X {\n    u8 a;\n}\nendpoint Demo\n{\n    first() => (u8 a)\n    second(u64 id) =|\n}\n"

	// when
	// ... its ids are parsed
	p := parseProtocol("Demo", source)

	// then
	// ... the reply to the first message takes an id of its own
	if p.ids["first"] != 1 || p.ids["second"] != 3 {
		t.Fatalf("ids = %v", p.ids)
	}
}

func TestConnCarriesSmallAndLargeMessagesWithFiles(t *testing.T) {
	// given
	// ... a connected pair, a file, and a payload too large for a frame
	a, b := connPair(t)
	fd, err := memfd([]byte("theme"))
	if err != nil {
		t.Fatal(err)
	}
	large := bytes.Repeat([]byte("x"), 200<<10)

	// when
	// ... a small message with the file and then the large one are sent
	errSmall := a.send([]byte("small"), []int{fd})
	errLarge := a.send(large, nil)
	small, smallErr := b.receive()
	big, bigErr := b.receive()

	// then
	// ... both arrive whole and the file is readable
	if errSmall != nil || errLarge != nil || smallErr != nil || bigErr != nil {
		t.Fatal(errSmall, errLarge, smallErr, bigErr)
	}
	content := make([]byte, 5)
	unix.Pread(small.fds[0], content, 0)
	if string(small.data) != "small" || string(content) != "theme" || !bytes.Equal(big.data, large) {
		t.Fatalf("small=%q file=%q large=%d bytes", small.data, content, len(big.data))
	}
}

func connPair(t *testing.T) (*conn, *conn) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	wrap := func(fd int) *conn {
		f := os.NewFile(uintptr(fd), "socket")
		defer f.Close()
		c, err := net.FileConn(f)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return newConn(c.(*net.UnixConn))
	}
	return wrap(fds[0]), wrap(fds[1])
}

func TestChangedMessagesOfAnotherVersionAreNamed(t *testing.T) {
	// given
	// ... a newer protocol with one message that we use changed, and another one changed that we do not use
	ours := "endpoint X {\n    view_load(u64 a) =|\n    never_used(u64 a) =|\n}"
	theirs := "endpoint X {\n    brand_new() =|\n    view_load(u64 a, bool b) =|\n    never_used(u32 a) =|\n}"

	// when
	// ... they are compared
	got := changedMessages(ours, theirs)

	// then
	// ... only the first counts
	if !slices.Equal(got, []string{"view_load"}) {
		t.Fatal(got)
	}
}
