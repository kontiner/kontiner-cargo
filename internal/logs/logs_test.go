package logs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/savana-id/kontiner/sdk"

	"github.com/savana-id/kontiner-cargo/internal/kontiner/kontinertest"
)

func texts(lines []Line) (l []string) {
	for _, x := range lines {
		l = append(l, x.Text)
	}
	return l
}

type follow struct {
	*testing.T
	*Follower
	fake *kontinertest.Fake
	base time.Time
}

func newFollow(t *testing.T) follow {
	f := kontinertest.New()
	return follow{t, NewFollower(f, "shop"), f, time.Now().Truncate(time.Millisecond)}
}

// log writes at a time after the start of the test.
func (f follow) log(instance string, at time.Duration, texts ...string) {
	for _, text := range texts {
		f.fake.Log("shop", instance, f.base.Add(at), "stdout", text)
	}
}

func (f follow) next(tail int, want ...string) News {
	f.Helper()
	n, err := f.Next(context.Background(), tail)
	if err != nil {
		f.Fatal(err)
	}
	if got := texts(n.Lines); !slices.Equal(got, want) {
		f.Errorf("got %q, want %q", got, want)
	}
	return n
}

func TestFollow(t *testing.T) {
	f := newFollow(t)
	f.next(10) // nothing runs yet
	f.log("a", 0, "1", "1")
	f.next(10, "1", "1") // the same text twice, at the same time
	f.next(10)
	f.log("a", 0, "1", "2") // and still at that time
	f.next(10, "1", "2")
	f.log("a", 2*time.Millisecond, "3")
	f.log("b", time.Millisecond, "b1") // another instance, a bit earlier
	f.next(10, "b1", "3")
	f.log("b", -time.Second, "b0") // its clock went back: it is not shown
	f.log("b", 3*time.Millisecond, "b2")
	f.next(10, "b2")
}

func TestFollowTail(t *testing.T) {
	f := newFollow(t)
	f.log("a", 0, "1", "2", "3")
	f.log("b", 0, "b1")
	f.next(2, "2", "3", "b1")
	f.log("a", 0, "4")
	f.next(2, "4")

	f = newFollow(t)
	f.log("a", 0, "1")
	f.next(0)
	f.log("a", 0, "2")
	f.next(0, "2")
}

func TestFollowAnInstanceThatCannotBeRead(t *testing.T) {
	f := newFollow(t)
	start := f.base
	f.now = func() time.Time { return start }
	f.log("a", 0, "a1")
	f.log("b", 0, "b1")
	f.next(10, "a1", "b1")
	f.fake.LogError("shop", "b", true)
	f.log("b", time.Millisecond, "b2")
	if n := f.next(10); !slices.Equal(n.Unreadable, []string{"b"}) {
		t.Errorf("unreadable: %v", n.Unreadable)
	}
	// Also after longer than the overlap, all is asked for.
	start = start.Add(5 * time.Minute)
	f.next(10)
	if got := start.Sub(f.from); got != 5*time.Minute {
		t.Errorf("goes back %s", got)
	}
	f.fake.LogError("shop", "b", false)
	f.next(10, "b2")
	if f.from != start {
		t.Error("does not go on from now")
	}
}

func TestFollowSaysThatLinesAreMissing(t *testing.T) {
	f := newFollow(t)
	f.log("a", 0, "1")
	f.log("b", 0, "b1")
	f.next(10, "1", "b1")
	var many []string
	for i := range MaxLines + 1 {
		many = append(many, fmt.Sprint(i))
	}
	f.log("a", time.Millisecond, many...)
	if n := f.next(10, many[1:]...); !slices.Equal(n.Missed, []string{"a"}) {
		t.Errorf("missed: %v", n.Missed)
	}
	f.log("a", 2*time.Millisecond, "x")
	if n := f.next(10, "x"); n.Missed != nil {
		t.Errorf("missed: %v", n.Missed)
	}

	// Kontiner was away for longer than a look goes back.
	later := time.Now().Add(time.Hour)
	f.now = func() time.Time { return later }
	f.fake.Fail(&sdk.TransportError{Err: errors.New("no route")})
	if _, err := f.Next(context.Background(), 0); err == nil {
		t.Error("no error")
	}
	f.fake.Fail(nil)
	f.fake.Log("shop", "c", time.Now(), "stdout", "c1")
	if n := f.next(10, "c1"); !slices.Equal(n.Missed, []string{"c"}) {
		t.Errorf("missed: %v", n.Missed)
	}
}

func TestParse(t *testing.T) {
	for record, want := range map[string][2]string{
		"2027-01-01T00:00:00.000Z stdout: a: b":  {"stdout", "a: b"},
		"2027-01-01T00:00:00.000Z stderr:   a ":  {"stderr", "  a "},
		"2027-01-01T00:00:00.000Z event: ":       {"event", ""},
		"2027-01-01T00:00:00.000Z not so: there": {"", "2027-01-01T00:00:00.000Z not so: there"},
		"":                                       {"", ""},
	} {
		if stream, text := parse(record); stream != want[0] || text != want[1] {
			t.Errorf("%q: got %q, %q", record, stream, text)
		}
	}
}
