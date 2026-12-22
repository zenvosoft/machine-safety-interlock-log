// Package domain holds the log of guard openings and safety stops, the rules
// that turn signals into findings, function tests and bypass permits.
//
// Nothing in here is a safety function. The safety controller of the machine
// protects people; this program only writes down what it reports.
package domain

import (
	"fmt"
	"strings"
	"time"

	"zenvosoft.com/machine-safety-interlock-log/internal/platform/store"
)

// Kinds of protective devices.
const (
	Guard     = "guard"
	Lock      = "lock"
	EStop     = "estop"
	Curtain   = "curtain"
	Scanner   = "scanner"
	TwoHand   = "twohand"
	Mat       = "mat"
	OtherKind = "other"
)

// Kind is a kind of device with its name.
type Kind struct{ Key, Name string }

// Kinds lists the device kinds.
var Kinds = []Kind{{Guard, "Guard door with interlock"}, {Lock, "Guard door with guard locking"}, {EStop, "Emergency stop"}, {Curtain, "Light curtain or light barrier"},
	{Scanner, "Area scanner"}, {TwoHand, "Two-hand control"}, {Mat, "Pressure mat or edge"}, {OtherKind, "Other device"}}

// Signals.
const (
	Open    = "open"    // guard open, light interrupted, button pressed
	Closed  = "closed"  // device at rest
	Fault   = "fault"   // the safety relay reports a fault of the device
	Running = "running" // dangerous movement possible
	Stopped = "stopped" // standstill
	Alive   = "alive"   // sign of life of the gateway
)

// Operating modes.
const (
	Auto  = "auto"
	Setup = "setup"
)

// How an opening happened.
const (
	AtStandstill = "standstill" // the machine stood already
	SafetyStop   = "stop"       // the machine ran, so the opening asked for a stop
	InSetup      = "setup"      // permitted movement in setup mode
	Bypassed     = "bypassed"   // the device was bypassed with a permit
)

// Settings are the limits for all machines.
type Settings struct {
	store.Meta
	NoStopSeconds int64 `json:"no_stop_seconds"` // no standstill after this time is a dangerous failure
	SilentMinutes int64 `json:"silent_minutes"`
	BypassHours   int64 `json:"bypass_hours"` // longest permitted bypass
}

func defaults() Settings { return Settings{NoStopSeconds: 10, SilentMinutes: 15, BypassHours: 24} }

// Machine is one machine with protective devices.
type Machine struct {
	store.Meta
	Code      string    `json:"code"`
	Name      string    `json:"name"`
	Area      string    `json:"area"`
	Connected bool      `json:"connected"` // signals are expected
	Active    bool      `json:"active"`
	Known     bool      `json:"known"` // at least one running or stopped signal arrived
	Running   bool      `json:"running"`
	Mode      string    `json:"mode"`
	Since     time.Time `json:"since"`
	RunID     int64     `json:"run_id"`  // the present run
	StopID    int64     `json:"stop_id"` // the safety stop that has not ended with a restart
	LastAt    time.Time `json:"last_at"` // time of the last signal
	ContactAt time.Time `json:"contact_at"`
}

// Label is the code with the name.
func (m Machine) Label() string { return label(m.Code, m.Name) }

// StateText is the movement in words.
func (m Machine) StateText() string {
	switch {
	case !m.Known && !m.Connected:
		return "Sends no signals"
	case !m.Known:
		return "Not known"
	case m.Running && m.Mode == Setup:
		return "Running in setup mode"
	case m.Running:
		return "Running"
	}
	return "Stands still"
}

// Device is one protective device.
type Device struct {
	store.Meta
	MachineID    int64     `json:"machine_id"`
	Code         string    `json:"code"`
	Name         string    `json:"name"`
	Kind         string    `json:"kind"`
	StopMillis   int64     `json:"stop_millis"`   // longest permitted time to standstill, 0 = not checked
	TestDays     int64     `json:"test_days"`     // interval of the function test, 0 = none
	ExpectHours  int64     `json:"expect_hours"`  // running hours without a change that raise suspicion, 0 = not checked
	SetupAllowed bool      `json:"setup_allowed"` // may be open while the machine moves in setup mode
	Active       bool      `json:"active"`
	State        string    `json:"state"` // open, closed, fault or empty
	Since        time.Time `json:"since"`
	OpeningID    int64     `json:"opening_id"` // the present opening
	TestedAt     time.Time `json:"tested_at"`  // last passed test
	NeedsTest    bool      `json:"needs_test"` // after a bypass or a failed test
}

// Label is the code with the name.
func (d Device) Label() string { return label(d.Code, d.Name) }

// KindText names the kind.
func (d Device) KindText() string {
	for _, k := range Kinds {
		if k.Key == d.Kind {
			return k.Name
		}
	}
	return d.Kind
}

// StateText is the state in words that fit the kind.
func (d Device) StateText() string {
	switch d.State {
	case Fault:
		return "Reports a fault"
	case Open:
		switch d.Kind {
		case EStop:
			return "Pressed"
		case Curtain, Scanner, Mat:
			return "Interrupted"
		case TwoHand:
			return "Released"
		}
		return "Open"
	case Closed:
		switch d.Kind {
		case EStop:
			return "Not pressed"
		case Curtain, Scanner, Mat:
			return "Free"
		case TwoHand:
			return "Held"
		}
		return "Closed"
	}
	return "Not known"
}

// TestDue is the last day for the next function test, zero when none.
func (d Device) TestDue() time.Time {
	if d.TestDays == 0 {
		return time.Time{}
	}
	from := d.TestedAt
	if from.IsZero() {
		from = d.CreatedAt
	}
	return from.AddDate(0, 0, int(d.TestDays))
}

// TestOverdue reports whether a test is needed now.
func (d Device) TestOverdue(now time.Time) bool {
	return d.Active && (d.NeedsTest || (d.TestDays > 0 && now.After(d.TestDue())))
}

// Opening is one time that a device left its rest position.
type Opening struct {
	store.Meta
	MachineID int64     `json:"machine_id"`
	DeviceID  int64     `json:"device_id"`
	OpenedAt  time.Time `json:"opened_at"`
	ClosedAt  time.Time `json:"closed_at"`
	How       string    `json:"how"`
	StopID    int64     `json:"stop_id"`
}

// HowText is the circumstance in words.
func (o Opening) HowText() string {
	switch o.How {
	case SafetyStop:
		return "Stopped the machine"
	case InSetup:
		return "Setup mode"
	case Bypassed:
		return "Bypassed with permit"
	}
	return "Machine stood still"
}

// Length is the time until the device was at rest again.
func (o Opening) Length() time.Duration {
	if o.ClosedAt.IsZero() {
		return 0
	}
	return o.ClosedAt.Sub(o.OpenedAt)
}

// Run is one period in which the machine ran.
type Run struct {
	store.Meta
	MachineID int64     `json:"machine_id"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
}

// Consequences of a stop.
const (
	NoHarm   = "none"
	NearMiss = "nearmiss"
	Injury   = "injury"
)

// Stop is one safety stop: a device asked a running machine to stop.
type Stop struct {
	store.Meta
	MachineID   int64     `json:"machine_id"`
	DeviceID    int64     `json:"device_id"`
	At          time.Time `json:"at"`
	StoppedAt   time.Time `json:"stopped_at"`
	RestartAt   time.Time `json:"restart_at"`
	NoStop      bool      `json:"no_stop"` // standstill did not come in time
	Slow        bool      `json:"slow"`    // standstill came later than permitted
	Manual      bool      `json:"manual"`  // written down by a person
	CauseID     int64     `json:"cause_id"`
	Comment     string    `json:"comment"`
	Harm        string    `json:"harm"`
	ExplainedBy string    `json:"explained_by"`
	ExplainedAt time.Time `json:"explained_at"`
	NeedsReview bool      `json:"needs_review"`
	ReviewedBy  string    `json:"reviewed_by"`
	ReviewedAt  time.Time `json:"reviewed_at"`
	Review      string    `json:"review"`
}

// StopTime is the time from the signal to standstill, 0 when not known.
func (s Stop) StopTime() time.Duration {
	if s.StoppedAt.IsZero() {
		return 0
	}
	return s.StoppedAt.Sub(s.At)
}

// Millis prints the stopping time.
func (s Stop) Millis() string {
	if s.StoppedAt.IsZero() || s.Manual {
		return "–"
	}
	return fmt.Sprintf("%d ms", s.StopTime().Milliseconds())
}

// Lost is the time from the signal to the restart, 0 when not known.
func (s Stop) Lost() time.Duration {
	if s.RestartAt.IsZero() {
		return 0
	}
	return s.RestartAt.Sub(s.At)
}

// StateText is the progress in words.
func (s Stop) StateText() string {
	switch {
	case s.ExplainedBy == "":
		return "Cause missing"
	case s.NeedsReview && s.ReviewedBy == "":
		return "Waits for review"
	case s.ReviewedBy != "":
		return "Reviewed"
	}
	return "Explained"
}

// Cause is a reason for a stop.
type Cause struct {
	store.Meta
	Name   string `json:"name"`
	Group  string `json:"group"`
	Active bool   `json:"active"`
}

// Groups of causes.
var Groups = []Kind{{"process", "Work needs access"}, {"emergency", "Danger or emergency"}, {"device", "Fault of the device"}, {"test", "Function test"}, {"unwanted", "By mistake"}}

// GroupText names the group.
func (c Cause) GroupText() string {
	for _, g := range Groups {
		if g.Key == c.Group {
			return g.Name
		}
	}
	return c.Group
}

// Kinds of findings.
const (
	DidNotStop   = "nostop"
	TooSlow      = "slow"
	RanOpen      = "ranopen"
	DeviceFault  = "fault"
	Flicker      = "flicker"
	NoChange     = "nochange"
	BypassLate   = "bypass"
	TestFailed   = "test"
	Harmed       = "harm"
	Defeated     = "defeated"
	OtherFinding = "other"
)

// Severities.
const (
	Critical = "critical"
	Major    = "major"
	Minor    = "minor"
)

// States of a finding.
const (
	FindingOpen      = "open"
	FindingAssigned  = "assigned"
	FindingDone      = "done"
	FindingClosed    = "closed"
	FindingDismissed = "dismissed"
)

// Finding is something that somebody must look at.
type Finding struct {
	store.Meta
	MachineID  int64     `json:"machine_id"`
	DeviceID   int64     `json:"device_id"`
	StopID     int64     `json:"stop_id"`
	Kind       string    `json:"kind"`
	Severity   string    `json:"severity"`
	Status     string    `json:"status"`
	Detail     string    `json:"detail"`
	FirstAt    time.Time `json:"first_at"`
	LastAt     time.Time `json:"last_at"`
	Count      int64     `json:"count"`
	ReportedBy string    `json:"reported_by"` // empty when found by the rules
	Owner      string    `json:"owner"`
	Action     string    `json:"action"`
	Due        time.Time `json:"due"`
	DoneBy     string    `json:"done_by"`
	DoneAt     time.Time `json:"done_at"`
	DoneNote   string    `json:"done_note"`
	ClosedBy   string    `json:"closed_by"`
	ClosedAt   time.Time `json:"closed_at"`
	CloseNote  string    `json:"close_note"`
}

// KindText names the kind of finding.
func KindText(kind string) string {
	switch kind {
	case DidNotStop:
		return "Machine did not stop"
	case TooSlow:
		return "Stopped too slowly"
	case RanOpen:
		return "Ran with an open guard"
	case DeviceFault:
		return "Device reports a fault"
	case Flicker:
		return "Contact flickers"
	case NoChange:
		return "Never opens, check for a bypass"
	case BypassLate:
		return "Bypass not ended in time"
	case TestFailed:
		return "Function test failed"
	case Harmed:
		return "Near miss or injury"
	case Defeated:
		return "Device defeated or damaged"
	}
	return "Other"
}

// KindText names the kind of this finding.
func (f Finding) KindText() string { return KindText(f.Kind) }

// StatusText is the state in words.
func (f Finding) StatusText() string { return title(f.Status) }

// Ended reports whether nothing more is to do.
func (f Finding) Ended() bool { return f.Status == FindingClosed || f.Status == FindingDismissed }

// Late reports whether the action should be finished already.
func (f Finding) Late(now time.Time) bool {
	return f.Status == FindingAssigned && !f.Due.IsZero() && now.After(f.Due.AddDate(0, 0, 1))
}

// Test is one function test of a device.
type Test struct {
	store.Meta
	DeviceID     int64     `json:"device_id"`
	At           time.Time `json:"at"`
	By           string    `json:"by"`
	Stops        bool      `json:"stops"`      // the machine stops when the device opens
	NoRestart    bool      `json:"no_restart"` // no start while the device is open, and none by closing it
	Undamaged    bool      `json:"undamaged"`  // device, cable, actuator and fixing are sound
	NotDefeated  bool      `json:"not_defeated"`
	MeasuredMsec int64     `json:"measured_msec"`
	Passed       bool      `json:"passed"`
	Note         string    `json:"note"`
}

// States of a permit.
const (
	PermitAsked    = "asked"
	PermitActive   = "active"
	PermitEnded    = "ended"
	PermitRejected = "rejected"
)

// Permit allows a device to be bypassed for a limited time.
type Permit struct {
	store.Meta
	DeviceID  int64     `json:"device_id"`
	Reason    string    `json:"reason"`
	Measures  string    `json:"measures"` // what protects people meanwhile
	Hours     int64     `json:"hours"`
	Status    string    `json:"status"`
	AskedBy   string    `json:"asked_by"`
	DecidedBy string    `json:"decided_by"`
	From      time.Time `json:"from"`
	Until     time.Time `json:"until"`
	EndedBy   string    `json:"ended_by"`
	EndedAt   time.Time `json:"ended_at"`
	Note      string    `json:"note"`
}

// StatusText is the state in words.
func (p Permit) StatusText() string {
	if p.Status == PermitAsked {
		return "Waits for decision"
	}
	return title(p.Status)
}

// Late reports whether an active bypass should have ended.
func (p Permit) Late(now time.Time) bool { return p.Status == PermitActive && now.After(p.Until) }

func label(code, name string) string {
	if name == "" {
		return code
	}
	return code + " " + name
}

func title(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func same(a, b string) bool { return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b)) }
