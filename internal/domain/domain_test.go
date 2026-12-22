package domain

import (
	"strings"
	"testing"
	"time"

	"zenvosoft.com/machine-safety-interlock-log/internal/platform/audit"
	"zenvosoft.com/machine-safety-interlock-log/internal/platform/store"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func refused(t *testing.T, err error, text string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), text) {
		t.Fatalf("got error %v, want %q", err, text)
	}
}

// bench is a press with a door (1), an emergency stop (2) and a setup door (3).
type bench struct {
	*testing.T
	s    *Service
	base time.Time
}

func setup(t *testing.T) bench {
	t.Helper()
	db, err := store.Open(t.TempDir())
	must(t, err)
	s := New(db, audit.New(db))
	must(t, db.Load())
	t.Cleanup(func() { db.Close() })
	id, err := s.SaveMachine("boss", Machine{Code: "P1", Connected: true})
	must(t, err)
	for _, d := range []Device{{Code: "DOOR", Kind: Guard, StopMillis: 300, ExpectHours: 8, TestDays: 30}, {Code: "ES", Kind: EStop}, {Code: "SET", Kind: Lock, SetupAllowed: true}} {
		d.MachineID = id
		_, err := s.SaveDevice("boss", d)
		must(t, err)
	}
	return bench{t, s, time.Now().Add(-48 * time.Hour).UTC()}
}

// send takes signals such as "1.5 DOOR open"; "-" stands for the machine.
func (b bench) send(lines ...string) Outcome {
	b.Helper()
	var in []Signal
	for _, l := range lines {
		p := strings.Fields(l)
		after, err := time.ParseDuration(p[0] + "s")
		must(b.T, err)
		x := Signal{At: b.base.Add(after), Machine: "p1", State: p[2]}
		if p[1] != "-" {
			x.Device = p[1]
		}
		if len(p) > 3 {
			x.Mode = p[3]
		}
		in = append(in, x)
	}
	out, err := b.s.Ingest("gateway", "api", in)
	must(b.T, err)
	return out
}

func (b bench) stops() []StopRow {
	b.Helper()
	list, err := b.s.Stops(Filter{To: time.Now()})
	must(b.T, err)
	return list
}

func (b bench) kinds(key string) string {
	b.Helper()
	list, err := b.s.Findings(Filter{Key: key})
	must(b.T, err)
	var out []string
	for _, f := range list {
		out = append(out, f.Finding.Kind)
	}
	return strings.Join(out, " ")
}

func TestStopIsMeasured(t *testing.T) {
	b := setup(t)
	// Sent in the wrong order on purpose: the time decides.
	b.send("10.25 - stopped", "0 - running auto", "10 DOOR open", "40 DOOR closed", "70 - running")
	list := b.stops()
	if len(list) != 1 || list[0].Stop.StopTime() != 250*time.Millisecond || list[0].Stop.Lost() != time.Minute || list[0].Stop.Slow {
		t.Fatalf("stops %+v", list)
	}
	if k := b.kinds(""); k != "" {
		t.Fatalf("findings %q", k)
	}
	out := b.send("10 DOOR open", "70 - running")
	if out.Accepted != 0 || out.Late != 1 || out.Repeated != 1 {
		t.Fatalf("a repeated message changed something: %+v", out)
	}
}

func TestTwoDevicesMakeOneStop(t *testing.T) {
	b := setup(t)
	b.send("0 - running", "10 DOOR open", "10.1 ES open", "10.2 - stopped", "20 SET open")
	if n := len(b.stops()); n != 1 {
		t.Fatalf("%d stops, want 1", n)
	}
	v, err := b.s.Stop(1)
	must(t, err)
	if len(v.Openings) != 3 {
		t.Fatalf("%d openings on the stop, want 3", len(v.Openings))
	}
}

func TestDangerousFindings(t *testing.T) {
	for _, c := range []struct {
		name, want string
		signals    []string
	}{
		{"slow", TooSlow, []string{"0 - running", "10 DOOR open", "10.301 - stopped"}},
		{"exactly in time", "", []string{"0 - running", "10 DOOR open", "10.3 - stopped"}},
		{"much too late", DidNotStop, []string{"0 - running", "10 DOOR open", "25 - stopped"}},
		{"ignored", DidNotStop, []string{"0 - running", "10 DOOR open", "25 DOOR closed"}},
		{"started open", RanOpen, []string{"0 - stopped", "10 DOOR open", "20 - running"}},
		{"setup mode", "", []string{"0 - stopped", "10 SET open", "20 - running setup"}},
		{"setup mode, wrong door", RanOpen, []string{"0 - stopped", "10 DOOR open", "20 - running setup"}},
		{"setup changed to automatic", RanOpen, []string{"0 - running setup", "10 SET open", "20 - running auto"}},
		{"fault", DeviceFault, []string{"0 - running", "10 ES fault"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := setup(t)
			b.send(c.signals...)
			if k := b.kinds(""); k != c.want {
				t.Fatalf("findings %q, want %q", k, c.want)
			}
		})
	}
}

func TestLateStandstillMessage(t *testing.T) {
	b := setup(t)
	b.send("0 - running", "10 DOOR open")
	must(t, b.s.Watch(time.Now(), false))
	if k := b.kinds(""); k != DidNotStop {
		t.Fatalf("findings %q", k)
	}
	b.send("10.2 - stopped")
	if x := b.stops()[0].Stop; x.NoStop || x.StopTime() != 200*time.Millisecond {
		t.Fatalf("stop %+v", x)
	}
	if k := b.kinds(FindingDismissed); k != DidNotStop {
		t.Fatalf("dismissed %q", k)
	}
}

func TestFlickerAndNoChange(t *testing.T) {
	b := setup(t)
	for i := range 5 {
		at := string(rune('1' + i))
		b.send(at+" DOOR open", at+".2 DOOR closed")
	}
	if k := b.kinds(""); k != Flicker {
		t.Fatalf("findings %q", k)
	}
	b.send("60 - running")
	must(t, b.s.Watch(b.base.Add(7*time.Hour), true))
	if k := b.kinds(""); k != Flicker {
		t.Fatalf("too early: %q", k)
	}
	must(t, b.s.Watch(b.base.Add(9*time.Hour), true))
	must(t, b.s.Watch(b.base.Add(10*time.Hour), true))
	list, err := b.s.Findings(Filter{})
	must(t, err)
	if len(list) != 2 || list[0].Finding.Kind != NoChange || list[0].Finding.Count != 1 {
		t.Fatalf("findings %+v", list)
	}
}

func TestBypassNeedsSecondPersonAndTest(t *testing.T) {
	b := setup(t)
	_, err := b.s.AskPermit("ann", Permit{DeviceID: 2, Hours: 1})
	refused(t, err, "must not be bypassed")
	_, err = b.s.AskPermit("ann", Permit{DeviceID: 1, Hours: 25})
	refused(t, err, "24 hours")
	id, err := b.s.AskPermit("ann", Permit{DeviceID: 1, Hours: 2})
	must(t, err)
	refused(t, b.s.ApprovePermit("ann", id, ""), "another person")
	must(t, b.s.ApprovePermit("bob", id, ""))
	b.send("0 - running", "10 DOOR open")
	if len(b.stops()) != 0 {
		t.Fatal("a bypassed device made a stop")
	}
	refused(t, b.s.EndPermit("ann", id), "to rest first")
	must(t, b.s.Watch(time.Now().Add(3*time.Hour), true))
	if k := b.kinds(""); k != BypassLate {
		t.Fatalf("findings %q", k)
	}
	b.send("20 DOOR closed")
	must(t, b.s.EndPermit("ann", id))
	if d, _ := b.s.Device(1); !d.NeedsTest {
		t.Fatal("no test is asked for after the bypass")
	}
	ok, err := b.s.RecordTest("ann", Test{DeviceID: 1, At: time.Now(), Stops: true, NoRestart: true, Undamaged: true, NotDefeated: true, MeasuredMsec: 300})
	must(t, err)
	if d, _ := b.s.Device(1); !ok || d.NeedsTest {
		t.Fatal("the test did not count")
	}
}

func TestCriticalFindingNeedsTest(t *testing.T) {
	b := setup(t)
	good := Test{DeviceID: 1, At: time.Now().Add(-time.Hour), Stops: true, NoRestart: true, Undamaged: true, NotDefeated: true, MeasuredMsec: 301, Note: "slow brake"}
	ok, err := b.s.RecordTest("ann", good)
	must(t, err)
	if ok {
		t.Fatal("a test above the permitted time passed")
	}
	refused(t, b.s.Dismiss("bob", 1, "fine"), "cannot be dismissed")
	must(t, b.s.Assign("bob", 1, "Ann", "New brake", time.Now()))
	must(t, b.s.Done("ann", 1, "changed"))
	refused(t, b.s.CloseFinding("ann", 1, ""), "another person")
	refused(t, b.s.CloseFinding("bob", 1, ""), "passed function test")
	good.At, good.MeasuredMsec = time.Now(), 200
	_, err = b.s.RecordTest("ann", good)
	must(t, err)
	must(t, b.s.CloseFinding("bob", 1, ""))
}

func TestReport(t *testing.T) {
	b := setup(t)
	b.send("0 - running", "3600 DOOR open", "3600.1 - stopped", "3650 DOOR closed", "3700 - running", "7300 DOOR open", "7300.3 - stopped", "7400 DOOR closed", "7500 ES open")
	r, err := b.s.Report(b.base.Add(-time.Minute), time.Now())
	must(t, err)
	m, d := r.Machines[0], r.Devices[0]
	if r.Openings != 3 || r.Standstill != 1 || m.Stops != 2 || m.Ran != 7200*time.Second+400*time.Millisecond || d.Mean != 200*time.Millisecond || d.Longest != 300*time.Millisecond || d.Lost != 100*time.Second {
		t.Fatalf("report %+v", r)
	}
	if rate := m.Rate(); rate < 99.9 || rate > 100 {
		t.Fatalf("rate %v, want 2 stops in 2 hours = 100", rate)
	}
}

func TestParseSignals(t *testing.T) {
	list, err := ParseSignals([]byte("\ufefftime;machine;device;state;mode\r\n31.05.2026 14:05:12,340;P1;;running;auto\n2026-05-31T14:05:13Z;P1;DOOR;open\n"))
	must(t, err)
	if len(list) != 2 || list[0].At.Nanosecond() != 340_000_000 || list[0].Mode != "auto" || list[1].Device != "DOOR" || !list[1].At.Equal(time.Date(2026, 5, 31, 14, 5, 13, 0, time.UTC)) {
		t.Fatalf("signals %+v", list)
	}
	for _, bad := range []string{"", "x;P1;;running", "2026-05-31 14:05:12;P1", "\xff\xfe"} {
		if _, err := ParseSignals([]byte(bad)); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
