package domain

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"zenvosoft.com/machine-safety-interlock-log/internal/platform/audit"
	"zenvosoft.com/machine-safety-interlock-log/internal/platform/fault"
	"zenvosoft.com/machine-safety-interlock-log/internal/platform/store"
)

// StopRow is a stop with its names.
type StopRow struct {
	Stop    Stop
	Machine Machine
	Device  Device
	Cause   Cause // ID zero when not explained
}

func (s *Service) stopRow(tx *store.Tx, x Stop) (r StopRow, err error) {
	r.Stop = x
	if r.Machine, err = s.machines.Get(tx, x.MachineID); err != nil {
		return r, err
	}
	if r.Device, err = s.devices.Get(tx, x.DeviceID); err != nil {
		return r, err
	}
	if x.CauseID != 0 {
		r.Cause, err = s.causes.Get(tx, x.CauseID)
	}
	return r, err
}

// stopRows returns the newest stops; limit 0 returns all.
func (s *Service) stopRows(tx *store.Tx, keep func(Stop) bool, limit int) ([]StopRow, error) {
	list := s.stops.List(tx, keep)
	slices.SortStableFunc(list, func(a, b Stop) int { return b.At.Compare(a.At) })
	if limit > 0 {
		list = list[:min(len(list), limit)]
	}
	out := make([]StopRow, 0, len(list))
	for _, x := range list {
		r, err := s.stopRow(tx, x)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, nil
}

// Stops lists stops, newest first. The key is open, review, slow or nostop.
func (s *Service) Stops(f Filter) (out []StopRow, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		out, err = s.stopRows(tx, func(x Stop) bool {
			if x.At.Before(f.From) || !x.At.Before(f.To) || (f.MachineID != 0 && x.MachineID != f.MachineID) {
				return false
			}
			switch f.Key {
			case "open":
				return x.ExplainedBy == ""
			case "review":
				return x.ExplainedBy != "" && x.NeedsReview && x.ReviewedBy == ""
			case "slow":
				return x.Slow
			case "nostop":
				return x.NoStop
			}
			return true
		}, 0)
		return err
	})
	return out, err
}

// StopView is everything on a stop page.
type StopView struct {
	StopRow
	Openings []OpeningRow
	Findings []Finding
	History  []audit.Entry
}

// Stop loads a stop page.
func (s *Service) Stop(id int64) (StopView, error) {
	var v StopView
	err := s.db.View(func(tx *store.Tx) error {
		x, err := s.stops.Get(tx, id)
		if err != nil {
			return err
		}
		if v.StopRow, err = s.stopRow(tx, x); err != nil {
			return err
		}
		if v.Openings, err = s.openingRows(tx, func(o Opening) bool { return o.StopID == id }, 0); err != nil {
			return err
		}
		v.Findings = s.findings.List(tx, func(f Finding) bool { return f.StopID == id })
		v.History = s.log.For(tx, "stop", id)
		return nil
	})
	return v, err
}

// Explanation is what the person at the machine says about a stop.
type Explanation struct {
	CauseID int64
	Comment string
	Harm    string
}

func (s *Service) explain(tx *store.Tx, actor string, x *Stop, e Explanation) error {
	c, err := s.causes.Get(tx, e.CauseID)
	if err != nil || !c.Active {
		return fault.Invalid("cause_id", "Choose a cause.")
	}
	if e.Harm != NoHarm && e.Harm != NearMiss && e.Harm != Injury {
		return fault.Invalid("harm", "Say whether somebody was in danger.")
	}
	if e.Comment == "" && (e.Harm != NoHarm || x.NoStop || c.Group == "emergency" || c.Group == "device") {
		return fault.Invalid("comment", "Describe what happened.")
	}
	x.CauseID, x.Comment, x.Harm, x.ExplainedBy, x.ExplainedAt = e.CauseID, e.Comment, e.Harm, actor, time.Now().UTC()
	if e.Harm != NoHarm {
		x.NeedsReview = true
	}
	return nil
}

func (s *Service) reportHarm(tx *store.Tx, actor string, x Stop) error {
	if x.Harm == NoHarm {
		return nil
	}
	what := "Near miss: "
	if x.Harm == Injury {
		what = "Injury: "
	}
	return s.find(tx, actor, Finding{MachineID: x.MachineID, DeviceID: x.DeviceID, StopID: x.ID, Kind: Harmed, Severity: Critical, LastAt: x.At, Detail: what + x.Comment, ReportedBy: actor})
}

// Explain stores the cause of a stop. It can be corrected until the review.
func (s *Service) Explain(actor string, id int64, e Explanation) error {
	return s.db.Update(func(tx *store.Tx) error {
		x, err := s.stops.Get(tx, id)
		if err != nil {
			return err
		}
		if x.ReviewedBy != "" {
			return fault.Invalid("", "This stop was reviewed and cannot be changed.")
		}
		if x.Harm == Injury && e.Harm != Injury || x.Harm == NearMiss && e.Harm == NoHarm {
			return fault.Invalid("harm", "A near miss or an injury was reported for this stop. The safety officer must settle that finding.")
		}
		worse := x.Harm != e.Harm
		if err := s.explain(tx, actor, &x, e); err != nil {
			return err
		}
		if err := s.stops.Update(tx, &x); err != nil {
			return err
		}
		c, err := s.causes.Get(tx, x.CauseID)
		if err != nil {
			return err
		}
		if err := s.log.Add(tx, actor, "explained", "stop", id, strings.TrimRight(c.Name+": "+x.Comment, ": ")); err != nil {
			return err
		}
		if worse {
			return s.reportHarm(tx, actor, x)
		}
		return nil
	})
}

// Review closes a stop that needs the judgement of a safety officer.
func (s *Service) Review(actor string, id int64, note string) error {
	if note == "" {
		return fault.Invalid("note", "Write the result of the review.")
	}
	return s.db.Update(func(tx *store.Tx) error {
		x, err := s.stops.Get(tx, id)
		if err != nil {
			return err
		}
		switch {
		case x.ExplainedBy == "":
			return fault.Invalid("", "The cause is missing.")
		case !x.NeedsReview:
			return fault.Invalid("", "This stop needs no review.")
		case x.ReviewedBy != "":
			return fault.Invalid("", "%s reviewed this stop already.", x.ReviewedBy)
		case x.ExplainedBy == actor:
			return fault.Denied("You explained this stop, so another person must review it.")
		}
		x.Review, x.ReviewedBy, x.ReviewedAt = note, actor, time.Now().UTC()
		if err := s.stops.Update(tx, &x); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "reviewed", "stop", id, note)
	})
}

// RecordStop writes down a stop on a machine that sends no signals.
func (s *Service) RecordStop(actor string, x Stop, e Explanation) (int64, error) {
	now := time.Now()
	if x.At.After(now) {
		return 0, fault.Invalid("at", "The time is in the future.")
	}
	if !x.RestartAt.IsZero() && (x.RestartAt.Before(x.At) || x.RestartAt.After(now)) {
		return 0, fault.Invalid("restart_at", "The restart must be after the stop and not in the future.")
	}
	var id int64
	err := s.db.Update(func(tx *store.Tx) error {
		d, err := s.devices.Get(tx, x.DeviceID)
		if err != nil || d.MachineID != x.MachineID || !d.Active {
			return fault.Invalid("device_id", "Choose a device of this machine.")
		}
		m, err := s.machines.Get(tx, x.MachineID)
		if err != nil {
			return err
		}
		if m.Connected {
			return fault.Invalid("", "%s sends its signals itself. Explain the recorded stop instead.", m.Code)
		}
		x.At, x.RestartAt, x.Manual, x.NeedsReview, x.Harm = x.At.UTC(), x.RestartAt.UTC(), true, d.Kind == EStop, NoHarm
		if err := s.explain(tx, actor, &x, e); err != nil {
			return err
		}
		if err := s.stops.Insert(tx, &x); err != nil {
			return err
		}
		id = x.ID
		if err := s.log.Add(tx, actor, "wrote down", "stop", id, d.Label()+" on "+m.Code); err != nil {
			return err
		}
		return s.reportHarm(tx, actor, x)
	})
	return id, err
}

func severityRank(s string) int { return slices.Index([]string{Critical, Major, Minor}, s) }

func sortFindings(list []Finding) {
	slices.SortStableFunc(list, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(severityRank(a.Severity), severityRank(b.Severity)), b.LastAt.Compare(a.LastAt))
	})
}

// FindingRow is a finding with its names.
type FindingRow struct {
	Finding Finding
	Machine Machine
	Device  Device // ID zero when the finding belongs to the machine
}

// Findings lists findings: open ones by severity, or those of a state. The
// key is empty for all that are not ended, "all", or a state.
func (s *Service) Findings(f Filter) ([]FindingRow, error) {
	var out []FindingRow
	err := s.db.View(func(tx *store.Tx) error {
		list := s.findings.List(tx, func(x Finding) bool {
			return (f.MachineID == 0 || x.MachineID == f.MachineID) && (f.Key == "all" || f.Key == x.Status || f.Key == "" && !x.Ended())
		})
		sortFindings(list)
		for _, x := range list {
			r := FindingRow{Finding: x}
			var err error
			if r.Machine, err = s.machines.Get(tx, x.MachineID); err != nil {
				return err
			}
			if x.DeviceID != 0 {
				if r.Device, err = s.devices.Get(tx, x.DeviceID); err != nil {
					return err
				}
			}
			if strings.Contains(strings.ToLower(x.KindText()+" "+x.Detail+" "+x.Owner), strings.ToLower(f.Search)) {
				out = append(out, r)
			}
		}
		return nil
	})
	return out, err
}

// FindingView is everything on a finding page.
type FindingView struct {
	FindingRow
	NeedsTest bool // a passed function test after the action is missing
	History   []audit.Entry
}

// Finding loads a finding page.
func (s *Service) Finding(id int64) (FindingView, error) {
	var v FindingView
	err := s.db.View(func(tx *store.Tx) error {
		x, err := s.findings.Get(tx, id)
		if err != nil {
			return err
		}
		v.Finding = x
		if v.Machine, err = s.machines.Get(tx, x.MachineID); err != nil {
			return err
		}
		if x.DeviceID != 0 {
			if v.Device, err = s.devices.Get(tx, x.DeviceID); err != nil {
				return err
			}
		}
		v.NeedsTest = s.testMissing(x, v.Device)
		v.History = s.log.For(tx, "finding", id)
		return nil
	})
	return v, err
}

// testMissing reports whether a critical finding on a device has no passed
// function test since the action was finished.
func (s *Service) testMissing(f Finding, d Device) bool {
	// The time of a test is entered in whole minutes.
	return f.Severity == Critical && f.DeviceID != 0 && !f.Ended() && (f.DoneAt.IsZero() || d.TestedAt.Before(f.DoneAt.Truncate(time.Minute)))
}

// ReportFinding stores what a person saw, for example a magnet taped to a
// switch.
func (s *Service) ReportFinding(actor string, f Finding) (int64, error) {
	if f.Kind != Defeated && f.Kind != OtherFinding {
		return 0, fault.Invalid("kind", "Choose what you found.")
	}
	if severityRank(f.Severity) < 0 {
		return 0, fault.Invalid("severity", "Choose the severity.")
	}
	var id int64
	err := s.db.Update(func(tx *store.Tx) error {
		if _, err := s.machines.Get(tx, f.MachineID); err != nil {
			return fault.Invalid("machine_id", "Choose a machine.")
		}
		if f.DeviceID != 0 {
			if d, err := s.devices.Get(tx, f.DeviceID); err != nil || d.MachineID != f.MachineID {
				return fault.Invalid("device_id", "Choose a device of this machine.")
			}
		} else if f.Kind == Defeated {
			return fault.Invalid("device_id", "Choose the device.")
		}
		f.ReportedBy, f.LastAt = actor, time.Now().UTC()
		if err := s.find(tx, actor, f); err != nil {
			return err
		}
		for _, x := range s.findings.List(tx, func(x Finding) bool { return x.ReportedBy == actor }) {
			id = x.ID
		}
		return nil
	})
	return id, err
}

func (s *Service) changeFinding(id int64, do func(tx *store.Tx, f *Finding) (action, detail string, err error), actor string) error {
	return s.db.Update(func(tx *store.Tx) error {
		f, err := s.findings.Get(tx, id)
		if err != nil {
			return err
		}
		if f.Ended() {
			return fault.Invalid("", "This finding is %s.", f.Status)
		}
		action, detail, err := do(tx, &f)
		if err != nil {
			return err
		}
		if err := s.findings.Update(tx, &f); err != nil {
			return err
		}
		return s.log.Add(tx, actor, action, "finding", id, detail)
	})
}

// Assign says who does what until when.
func (s *Service) Assign(actor string, id int64, owner, action string, due time.Time) error {
	return s.changeFinding(id, func(_ *store.Tx, f *Finding) (string, string, error) {
		f.Status, f.Owner, f.Action, f.Due = FindingAssigned, owner, action, due
		f.DoneBy, f.DoneAt, f.DoneNote = "", time.Time{}, ""
		return "assigned", owner + ": " + action, nil
	}, actor)
}

// Done records that the action is finished.
func (s *Service) Done(actor string, id int64, note string) error {
	if note == "" {
		return fault.Invalid("note", "Write what was done.")
	}
	return s.changeFinding(id, func(_ *store.Tx, f *Finding) (string, string, error) {
		if f.Status != FindingAssigned {
			return "", "", fault.Invalid("", "Assign the finding first.")
		}
		f.Status, f.DoneBy, f.DoneAt, f.DoneNote = FindingDone, actor, time.Now().UTC(), note
		return "done", note, nil
	}, actor)
}

// CloseFinding confirms that the action helped. Another person than the one
// who did it must confirm, and a critical finding on a device needs a passed
// function test after the action.
func (s *Service) CloseFinding(actor string, id int64, note string) error {
	return s.changeFinding(id, func(tx *store.Tx, f *Finding) (string, string, error) {
		if f.Status != FindingDone {
			return "", "", fault.Invalid("", "The action is not finished yet.")
		}
		if f.DoneBy == actor {
			return "", "", fault.Denied("You finished the action, so another person must confirm it.")
		}
		if f.DeviceID != 0 {
			d, err := s.devices.Get(tx, f.DeviceID)
			if err != nil {
				return "", "", err
			}
			if s.testMissing(*f, d) {
				return "", "", fault.Invalid("", "This finding is critical. Record a passed function test of %s after the action first.", d.Label())
			}
		}
		f.Status, f.ClosedBy, f.ClosedAt, f.CloseNote = FindingClosed, actor, time.Now().UTC(), note
		return "closed", note, nil
	}, actor)
}

// Dismiss ends a finding without action. Critical findings cannot be
// dismissed.
func (s *Service) Dismiss(actor string, id int64, note string) error {
	if note == "" {
		return fault.Invalid("note", "Write why no action is needed.")
	}
	return s.changeFinding(id, func(_ *store.Tx, f *Finding) (string, string, error) {
		if f.Severity == Critical {
			return "", "", fault.Invalid("", "A critical finding needs an action and cannot be dismissed.")
		}
		f.Status, f.ClosedBy, f.ClosedAt, f.CloseNote = FindingDismissed, actor, time.Now().UTC(), note
		return "dismissed", note, nil
	}, actor)
}

// RecordTest stores a function test. It passes only when every point is
// fulfilled and the measured time is within the permitted one.
func (s *Service) RecordTest(actor string, t Test) (bool, error) {
	if t.At.After(time.Now()) {
		return false, fault.Invalid("at", "The time is in the future.")
	}
	err := s.db.Update(func(tx *store.Tx) error {
		d, err := s.devices.Get(tx, t.DeviceID)
		if err != nil {
			return err
		}
		if !d.Active {
			return fault.Invalid("", "This device is not in use.")
		}
		if p, ok := s.permits.First(tx, func(p Permit) bool { return p.DeviceID == d.ID && p.Status == PermitActive }); ok {
			return fault.Invalid("", "The device is bypassed until %s. End the bypass before the test.", p.Until.Local().Format("2 Jan 15:04"))
		}
		var wrong []string
		for _, c := range []struct {
			ok   bool
			text string
		}{{t.Stops, "the machine does not stop"}, {t.NoRestart, "the machine can start with the device open or by closing it"}, {t.Undamaged, "device or fixing damaged"},
			{t.NotDefeated, "device defeated"}, {t.MeasuredMsec == 0 || d.StopMillis == 0 || t.MeasuredMsec <= d.StopMillis, fmt.Sprintf("stopping time %d ms, permitted %d ms", t.MeasuredMsec, d.StopMillis)}} {
			if !c.ok {
				wrong = append(wrong, c.text)
			}
		}
		t.Passed, t.By, t.At = len(wrong) == 0, actor, t.At.UTC()
		if !t.Passed && t.Note == "" {
			return fault.Invalid("note", "Not every point is fulfilled. Write what you found.")
		}
		if err := s.tests.Insert(tx, &t); err != nil {
			return err
		}
		if t.Passed {
			if t.At.After(d.TestedAt) {
				d.TestedAt, d.NeedsTest = t.At, false
			}
		} else {
			d.NeedsTest = true
		}
		if err := s.devices.Update(tx, &d); err != nil {
			return err
		}
		if t.Passed {
			return s.log.Add(tx, actor, "tested", "device", d.ID, strings.TrimSpace("passed "+t.Note))
		}
		if err := s.log.Add(tx, actor, "tested", "device", d.ID, "failed: "+strings.Join(wrong, ", ")); err != nil {
			return err
		}
		return s.find(tx, actor, Finding{MachineID: d.MachineID, DeviceID: d.ID, Kind: TestFailed, Severity: Critical, LastAt: t.At, Detail: d.Label() + ": " + strings.Join(wrong, ", ") + ". " + t.Note})
	})
	return t.Passed, err
}

// AskPermit asks for a bypass.
func (s *Service) AskPermit(actor string, p Permit) (int64, error) {
	err := s.db.Update(func(tx *store.Tx) error {
		d, err := s.devices.Get(tx, p.DeviceID)
		if err != nil {
			return err
		}
		if !d.Active {
			return fault.Invalid("", "This device is not in use.")
		}
		if d.Kind == EStop {
			return fault.Invalid("", "An emergency stop must not be bypassed. Take the machine out of operation instead.")
		}
		if longest := s.rules(tx).BypassHours; p.Hours > longest {
			return fault.Invalid("hours", "The longest permitted bypass is %d hours.", longest)
		}
		if x, ok := s.permits.First(tx, func(x Permit) bool {
			return x.DeviceID == d.ID && (x.Status == PermitAsked || x.Status == PermitActive)
		}); ok {
			return fault.Invalid("", "There is a permit already: %s, asked by %s.", strings.ToLower(x.StatusText()), x.AskedBy)
		}
		p.Status, p.AskedBy = PermitAsked, actor
		if err := s.permits.Insert(tx, &p); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "asked for a bypass", "device", d.ID, fmt.Sprintf("%d hours: %s", p.Hours, p.Reason))
	})
	return p.ID, err
}

func (s *Service) changePermit(actor string, id int64, status string, do func(d *Device, p *Permit) (action, detail string, err error)) error {
	return s.db.Update(func(tx *store.Tx) error {
		p, err := s.permits.Get(tx, id)
		if err != nil {
			return err
		}
		if p.Status != status {
			return fault.Invalid("", "This permit is not possible any more: %s.", strings.ToLower(p.StatusText()))
		}
		d, err := s.devices.Get(tx, p.DeviceID)
		if err != nil {
			return err
		}
		action, detail, err := do(&d, &p)
		if err != nil {
			return err
		}
		if err := s.permits.Update(tx, &p); err != nil {
			return err
		}
		if err := s.devices.Update(tx, &d); err != nil {
			return err
		}
		return s.log.Add(tx, actor, action, "device", d.ID, detail)
	})
}

// ApprovePermit starts a bypass. The time runs from now.
func (s *Service) ApprovePermit(actor string, id int64, note string) error {
	return s.changePermit(actor, id, PermitAsked, func(d *Device, p *Permit) (string, string, error) {
		if p.AskedBy == actor {
			return "", "", fault.Denied("You asked for this bypass, so another person must decide.")
		}
		if !d.Active {
			return "", "", fault.Invalid("", "This device is not in use.")
		}
		now := time.Now().UTC()
		p.Status, p.DecidedBy, p.From, p.Until, p.Note = PermitActive, actor, now, now.Add(time.Duration(p.Hours)*time.Hour), note
		return "permitted the bypass", "until " + p.Until.Local().Format("2 Jan 2006 15:04"), nil
	})
}

// RejectPermit refuses a bypass, or takes the request back.
func (s *Service) RejectPermit(actor string, id int64, note string) error {
	if note == "" {
		return fault.Invalid("note", "Write why the bypass is refused.")
	}
	return s.changePermit(actor, id, PermitAsked, func(_ *Device, p *Permit) (string, string, error) {
		p.Status, p.DecidedBy, p.Note = PermitRejected, actor, note
		return "refused the bypass", note, nil
	})
}

// EndPermit records that the device protects again. A function test must
// follow.
func (s *Service) EndPermit(actor string, id int64) error {
	return s.changePermit(actor, id, PermitActive, func(d *Device, p *Permit) (string, string, error) {
		if d.State == Open || d.State == Fault {
			return "", "", fault.Invalid("", "The last signal of %s says: %s. Bring it to rest first.", d.Label(), strings.ToLower(d.StateText()))
		}
		p.Status, p.EndedBy, p.EndedAt = PermitEnded, actor, time.Now().UTC()
		d.NeedsTest = true
		return "ended the bypass", "function test needed", nil
	})
}

// PermitRow is a permit with its names.
type PermitRow struct {
	Permit  Permit
	Device  Device
	Machine Machine
	Late    bool
}

// Permits lists permits, newest first. The key is empty for all that are not
// ended, or "all".
func (s *Service) Permits(all bool) ([]PermitRow, error) {
	var out []PermitRow
	now := time.Now()
	err := s.db.View(func(tx *store.Tx) error {
		for _, p := range s.permits.List(tx, func(p Permit) bool { return all || p.Status == PermitAsked || p.Status == PermitActive }) {
			d, err := s.devices.Get(tx, p.DeviceID)
			if err != nil {
				return err
			}
			m, err := s.machines.Get(tx, d.MachineID)
			if err != nil {
				return err
			}
			out = append(out, PermitRow{p, d, m, p.Late(now)})
		}
		return nil
	})
	slices.Reverse(out)
	return out, err
}

// TestPlan lists the devices that need a function test, the most urgent first.
// days limits the view into the future.
func (s *Service) TestPlan(days int) ([]DeviceRow, error) {
	var out []DeviceRow
	now := time.Now()
	err := s.db.View(func(tx *store.Tx) error {
		for _, d := range s.devices.List(tx, func(d Device) bool {
			return d.Active && (d.NeedsTest || d.TestDays > 0 && d.TestDue().Before(now.AddDate(0, 0, days)))
		}) {
			r, err := s.deviceRow(tx, d, now)
			if err != nil {
				return err
			}
			if r.Machine.Active {
				out = append(out, r)
			}
		}
		return nil
	})
	slices.SortStableFunc(out, func(a, b DeviceRow) int {
		if a.Device.NeedsTest != b.Device.NeedsTest {
			if a.Device.NeedsTest {
				return -1
			}
			return 1
		}
		return a.Device.TestDue().Compare(b.Device.TestDue())
	})
	return out, err
}
