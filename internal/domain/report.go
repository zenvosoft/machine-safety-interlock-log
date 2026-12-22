package domain

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"zenvosoft.com/machine-safety-interlock-log/internal/platform/store"
)

// Overview is the start page after sign-in.
type Overview struct {
	Machines  []MachineRow
	Critical  int
	Findings  int
	Late      int // assigned findings after their due date
	Unknown   int // stops without a cause
	Reviews   int
	Bypassed  int
	Tests     int
	StopsDay  int
	OpenDay   int
	Attention []FindingRow
	Causeless []StopRow
}

func startOfDay(t time.Time) time.Time {
	t = t.Local()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
}

// Overview loads the overview.
func (s *Service) Overview() (Overview, error) {
	var v Overview
	var err error
	if v.Machines, err = s.Machines("", false); err != nil {
		return v, err
	}
	for _, m := range v.Machines {
		v.Tests += m.Tests
		v.Bypassed += m.Bypassed
	}
	if v.Attention, err = s.Findings(Filter{}); err != nil {
		return v, err
	}
	now := time.Now()
	for _, f := range v.Attention {
		v.Findings++
		if f.Finding.Severity == Critical {
			v.Critical++
		}
		if f.Finding.Late(now) {
			v.Late++
		}
	}
	v.Attention = v.Attention[:min(len(v.Attention), 10)]
	day := startOfDay(now)
	err = s.db.View(func(tx *store.Tx) error {
		v.Unknown = s.stops.Count(tx, func(x Stop) bool { return x.ExplainedBy == "" })
		v.Reviews = s.stops.Count(tx, func(x Stop) bool { return x.ExplainedBy != "" && x.NeedsReview && x.ReviewedBy == "" })
		v.StopsDay = s.stops.Count(tx, func(x Stop) bool { return !x.At.Before(day) })
		v.OpenDay = s.openings.Count(tx, func(o Opening) bool { return !o.OpenedAt.Before(day) })
		v.Causeless, err = s.stopRows(tx, func(x Stop) bool { return x.ExplainedBy == "" }, 10)
		return err
	})
	return v, err
}

// Count is a named number.
type Count struct {
	Label string
	N     int
}

func counts(m map[string]int, limit int) []Count {
	out := make([]Count, 0, len(m))
	for k, n := range m {
		out = append(out, Count{k, n})
	}
	slices.SortFunc(out, func(a, b Count) int { return cmp.Or(-cmp.Compare(a.N, b.N), cmp.Compare(a.Label, b.Label)) })
	return out[:min(len(out), limit)]
}

// DeviceReport is one device in the report.
type DeviceReport struct {
	Machine  Machine
	Device   Device
	Openings int
	Stops    int
	Lost     time.Duration // sum of the times from stop to restart
	Mean     time.Duration // of the measured stopping times
	Longest  time.Duration
	measured int
}

// MachineReport is one machine in the report.
type MachineReport struct {
	Machine Machine
	Ran     time.Duration
	Stops   int
	Lost    time.Duration
}

// Rate is safety stops for 100 running hours, 0 without running time.
func (r MachineReport) Rate() float64 {
	if r.Ran <= 0 {
		return 0
	}
	return float64(r.Stops) / r.Ran.Hours() * 100
}

// Report covers a period.
type Report struct {
	Openings   int
	Standstill int // openings while the machine stood already
	Stops      int
	Explained  int
	NoStop     int
	Slow       int
	Harm       int
	Lost       time.Duration
	Passed     int
	Failed     int
	Bypasses   int
	Machines   []MachineReport
	Devices    []DeviceReport
	Causes     []Count
	Groups     []Count
	Hours      []Count // stops by hour of the day, 24 entries
	Findings   []Count
}

// Quiet is the share of openings at standstill in percent.
func (r Report) Quiet() float64 {
	if r.Openings == 0 {
		return 0
	}
	return 100 * float64(r.Standstill) / float64(r.Openings)
}

// Report counts what happened from from (included) to to (not included).
func (s *Service) Report(from, to time.Time) (Report, error) {
	var r Report
	in := func(t time.Time) bool { return !t.Before(from) && t.Before(to) }
	end := to
	if now := time.Now(); now.Before(end) {
		end = now
	}
	err := s.db.View(func(tx *store.Tx) error {
		machines := map[int64]*MachineReport{}
		for _, m := range s.machines.List(tx, nil) {
			machines[m.ID] = &MachineReport{Machine: m, Ran: s.runTime(tx, m.ID, from, end)}
		}
		devices := map[int64]*DeviceReport{}
		for _, d := range s.devices.List(tx, nil) {
			devices[d.ID] = &DeviceReport{Device: d, Machine: machines[d.MachineID].Machine}
		}
		for _, o := range s.openings.List(tx, func(o Opening) bool { return in(o.OpenedAt) }) {
			r.Openings++
			if o.How == AtStandstill {
				r.Standstill++
			}
			devices[o.DeviceID].Openings++
		}
		causes, groups, hours := map[string]int{}, map[string]int{}, make([]int, 24)
		for _, x := range s.stops.List(tx, func(x Stop) bool { return in(x.At) }) {
			r.Stops++
			d, m := devices[x.DeviceID], machines[x.MachineID]
			d.Stops++
			m.Stops++
			r.Lost += x.Lost()
			d.Lost += x.Lost()
			m.Lost += x.Lost()
			if !x.Manual && !x.StoppedAt.IsZero() {
				d.measured++
				d.Mean += x.StopTime()
				d.Longest = max(d.Longest, x.StopTime())
			}
			if x.NoStop {
				r.NoStop++
			}
			if x.Slow {
				r.Slow++
			}
			if x.Harm != NoHarm {
				r.Harm++
			}
			hours[x.At.Local().Hour()]++
			if x.CauseID == 0 {
				causes["Cause missing"]++
				groups["Cause missing"]++
				continue
			}
			r.Explained++
			c, err := s.causes.Get(tx, x.CauseID)
			if err != nil {
				return err
			}
			causes[c.Name]++
			groups[c.GroupText()]++
		}
		r.Causes, r.Groups = counts(causes, 10), counts(groups, 10)
		for h, n := range hours {
			r.Hours = append(r.Hours, Count{fmt.Sprintf("%02d:00", h), n})
		}
		for _, t := range s.tests.List(tx, func(t Test) bool { return in(t.At) }) {
			if t.Passed {
				r.Passed++
			} else {
				r.Failed++
			}
		}
		r.Bypasses = s.permits.Count(tx, func(p Permit) bool { return !p.From.IsZero() && in(p.From) })
		found := map[string]int{}
		for _, f := range s.findings.List(tx, func(f Finding) bool { return in(f.FirstAt) }) {
			found[f.KindText()]++
		}
		r.Findings = counts(found, 20)
		for _, d := range devices {
			if d.Openings > 0 || d.Stops > 0 {
				if d.measured > 0 {
					d.Mean /= time.Duration(d.measured)
				}
				r.Devices = append(r.Devices, *d)
			}
		}
		for _, m := range machines {
			if m.Ran > 0 || m.Stops > 0 {
				r.Machines = append(r.Machines, *m)
			}
		}
		return nil
	})
	slices.SortFunc(r.Devices, func(a, b DeviceReport) int {
		return cmp.Or(-cmp.Compare(a.Stops, b.Stops), -cmp.Compare(a.Openings, b.Openings), cmp.Compare(a.Device.ID, b.Device.ID))
	})
	slices.SortFunc(r.Machines, func(a, b MachineReport) int {
		return cmp.Or(-cmp.Compare(a.Stops, b.Stops), cmp.Compare(a.Machine.Code, b.Machine.Code))
	})
	return r, err
}
