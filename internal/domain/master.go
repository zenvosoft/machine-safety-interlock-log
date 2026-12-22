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

// Service is the entry point to all operations.
type Service struct {
	db       *store.DB
	log      *audit.Log
	settings *store.Table[Settings, *Settings]
	machines *store.Table[Machine, *Machine]
	devices  *store.Table[Device, *Device]
	openings *store.Table[Opening, *Opening]
	runs     *store.Table[Run, *Run]
	stops    *store.Table[Stop, *Stop]
	causes   *store.Table[Cause, *Cause]
	findings *store.Table[Finding, *Finding]
	tests    *store.Table[Test, *Test]
	permits  *store.Table[Permit, *Permit]
}

// New registers the tables.
func New(db *store.DB, log *audit.Log) *Service {
	return &Service{
		db: db, log: log,
		settings: store.NewTable[Settings](db, "settings"),
		machines: store.NewTable[Machine](db, "machines"),
		devices:  store.NewTable[Device](db, "devices"),
		openings: store.NewTable[Opening](db, "openings"),
		runs:     store.NewTable[Run](db, "runs"),
		stops:    store.NewTable[Stop](db, "stops"),
		causes:   store.NewTable[Cause](db, "causes"),
		findings: store.NewTable[Finding](db, "findings"),
		tests:    store.NewTable[Test](db, "tests"),
		permits:  store.NewTable[Permit](db, "permits"),
	}
}

func (s *Service) rules(tx *store.Tx) Settings {
	if v, ok := s.settings.First(tx, nil); ok {
		return v
	}
	return defaults()
}

// Settings returns the limits.
func (s *Service) Settings() (v Settings, err error) {
	err = s.db.View(func(tx *store.Tx) error { v = s.rules(tx); return nil })
	return v, err
}

// SaveSettings replaces the limits.
func (s *Service) SaveSettings(actor string, v Settings) error {
	return s.db.Update(func(tx *store.Tx) error {
		old, exists := s.settings.First(tx, nil)
		var err error
		if exists {
			v.Meta = old.Meta
			err = s.settings.Update(tx, &v)
		} else {
			err = s.settings.Insert(tx, &v)
		}
		if err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "settings", v.ID, fmt.Sprintf("no standstill after %d s, silent after %d min, longest bypass %d h", v.NoStopSeconds, v.SilentMinutes, v.BypassHours))
	})
}

func inUse(old, now bool) string {
	switch {
	case old && !now:
		return ", taken out of use"
	case now && !old:
		return ", in use again"
	}
	return ""
}

// SaveMachine adds a machine when m.ID is zero and changes its description
// otherwise.
func (s *Service) SaveMachine(actor string, m Machine) (int64, error) {
	err := s.db.Update(func(tx *store.Tx) error {
		if x, dup := s.machines.First(tx, func(x Machine) bool { return x.ID != m.ID && same(x.Code, m.Code) }); dup {
			return fault.Invalid("code", "Machine %s already exists.", x.Code)
		}
		if m.ID == 0 {
			m.Active = true
			if err := s.machines.Insert(tx, &m); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "created", "machine", m.ID, m.Label())
		}
		old, err := s.machines.Get(tx, m.ID)
		if err != nil {
			return err
		}
		detail := m.Label() + inUse(old.Active, m.Active)
		old.Code, old.Name, old.Area, old.Connected, old.Active = m.Code, m.Name, m.Area, m.Connected, m.Active
		if err := s.machines.Update(tx, &old); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "machine", m.ID, detail)
	})
	return m.ID, err
}

// SaveDevice adds a device when d.ID is zero and changes its description
// otherwise.
func (s *Service) SaveDevice(actor string, d Device) (int64, error) {
	if !slices.ContainsFunc(Kinds, func(k Kind) bool { return k.Key == d.Kind }) {
		return 0, fault.Invalid("kind", "Choose the kind of device.")
	}
	if d.Kind == EStop && d.SetupAllowed {
		return 0, fault.Invalid("setup_allowed", "A machine must never move while its emergency stop is pressed.")
	}
	err := s.db.Update(func(tx *store.Tx) error {
		m, err := s.machines.Get(tx, d.MachineID)
		if err != nil {
			return err
		}
		if x, dup := s.devices.First(tx, func(x Device) bool { return x.ID != d.ID && x.MachineID == d.MachineID && same(x.Code, d.Code) }); dup {
			return fault.Invalid("code", "%s already has a device %s.", m.Code, x.Code)
		}
		if d.ID == 0 {
			d.Active = true
			if err := s.devices.Insert(tx, &d); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "added", "device", d.ID, d.Label()+" on "+m.Code)
		}
		old, err := s.devices.Get(tx, d.ID)
		if err != nil {
			return err
		}
		detail := d.Label()
		if old.StopMillis != d.StopMillis {
			detail += fmt.Sprintf(", permitted stopping time %d ms -> %d ms", old.StopMillis, d.StopMillis)
		}
		if old.TestDays != d.TestDays {
			detail += fmt.Sprintf(", test interval %d days -> %d days", old.TestDays, d.TestDays)
		}
		detail += inUse(old.Active, d.Active)
		old.Code, old.Name, old.Kind, old.StopMillis, old.TestDays = d.Code, d.Name, d.Kind, d.StopMillis, d.TestDays
		old.ExpectHours, old.SetupAllowed, old.Active = d.ExpectHours, d.SetupAllowed, d.Active
		if err := s.devices.Update(tx, &old); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "device", d.ID, detail)
	})
	return d.ID, err
}

// SaveCause adds a cause when c.ID is zero and changes it otherwise.
func (s *Service) SaveCause(actor string, c Cause) (int64, error) {
	if !slices.ContainsFunc(Groups, func(k Kind) bool { return k.Key == c.Group }) {
		return 0, fault.Invalid("group", "Choose a group.")
	}
	err := s.db.Update(func(tx *store.Tx) error {
		if x, dup := s.causes.First(tx, func(x Cause) bool { return x.ID != c.ID && same(x.Name, c.Name) }); dup {
			return fault.Invalid("name", "The cause %s already exists.", x.Name)
		}
		if c.ID == 0 {
			c.Active = true
			if err := s.causes.Insert(tx, &c); err != nil {
				return err
			}
			return s.log.Add(tx, actor, "created", "cause", c.ID, c.Name)
		}
		old, err := s.causes.Get(tx, c.ID)
		if err != nil {
			return err
		}
		c.Meta = old.Meta
		if err := s.causes.Update(tx, &c); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "changed", "cause", c.ID, c.Name+inUse(old.Active, c.Active))
	})
	return c.ID, err
}

// Causes lists the causes by group and name.
func (s *Service) Causes(activeOnly bool) (out []Cause, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		out = s.causes.List(tx, func(c Cause) bool { return c.Active || !activeOnly })
		return nil
	})
	slices.SortStableFunc(out, func(a, b Cause) int { return cmp.Or(cmp.Compare(a.Group, b.Group), cmp.Compare(a.Name, b.Name)) })
	return out, err
}

// Cause returns one cause.
func (s *Service) Cause(id int64) (c Cause, err error) {
	err = s.db.View(func(tx *store.Tx) error { c, err = s.causes.Get(tx, id); return err })
	return c, err
}

// Machine returns one machine.
func (s *Service) Machine(id int64) (m Machine, err error) {
	err = s.db.View(func(tx *store.Tx) error { m, err = s.machines.Get(tx, id); return err })
	return m, err
}

// Device returns one device.
func (s *Service) Device(id int64) (d Device, err error) {
	err = s.db.View(func(tx *store.Tx) error { d, err = s.devices.Get(tx, id); return err })
	return d, err
}

// MachineRow is a machine with what matters now.
type MachineRow struct {
	Machine  Machine
	Devices  int
	OpenNow  []Device // not at rest
	Bypassed int
	Findings int
	Critical int
	Tests    int // overdue
	Silent   bool
}

// Class is the colour of the machine on the overview.
func (r MachineRow) Class() string {
	switch {
	case r.Critical > 0:
		return "bad"
	case r.Findings > 0 || r.Bypassed > 0 || r.Tests > 0 || r.Silent:
		return "warn"
	case !r.Machine.Known:
		return "none"
	}
	return "good"
}

func (s *Service) machineRow(tx *store.Tx, m Machine, now time.Time) MachineRow {
	r := MachineRow{Machine: m}
	r.Silent = m.Active && m.Connected && now.Sub(m.ContactAt) > time.Duration(s.rules(tx).SilentMinutes)*time.Minute
	for _, d := range s.devices.List(tx, func(d Device) bool { return d.MachineID == m.ID && d.Active }) {
		r.Devices++
		if d.State == Open || d.State == Fault {
			r.OpenNow = append(r.OpenNow, d)
		}
		if d.TestOverdue(now) {
			r.Tests++
		}
		if s.permits.Count(tx, func(p Permit) bool { return p.DeviceID == d.ID && p.Status == PermitActive }) > 0 {
			r.Bypassed++
		}
	}
	for _, f := range s.findings.List(tx, func(f Finding) bool { return f.MachineID == m.ID && !f.Ended() }) {
		r.Findings++
		if f.Severity == Critical {
			r.Critical++
		}
	}
	return r
}

// Machines lists machines by code. state is empty for those in use or "all".
func (s *Service) Machines(search string, all bool) ([]MachineRow, error) {
	search = strings.ToLower(search)
	var out []MachineRow
	now := time.Now()
	err := s.db.View(func(tx *store.Tx) error {
		for _, m := range s.machines.List(tx, func(m Machine) bool {
			return (m.Active || all) && strings.Contains(strings.ToLower(m.Label()+" "+m.Area), search)
		}) {
			out = append(out, s.machineRow(tx, m, now))
		}
		return nil
	})
	slices.SortStableFunc(out, func(a, b MachineRow) int { return cmp.Compare(a.Machine.Code, b.Machine.Code) })
	return out, err
}

// DeviceRow is a device with its machine.
type DeviceRow struct {
	Device   Device
	Machine  Machine
	Permit   Permit // active, ID zero when none
	Findings int
	Overdue  bool
	Openings int // in the last 30 days
}

func (s *Service) deviceRow(tx *store.Tx, d Device, now time.Time) (DeviceRow, error) {
	r := DeviceRow{Device: d, Overdue: d.TestOverdue(now)}
	var err error
	if r.Machine, err = s.machines.Get(tx, d.MachineID); err != nil {
		return r, err
	}
	r.Permit, _ = s.permits.First(tx, func(p Permit) bool { return p.DeviceID == d.ID && p.Status == PermitActive })
	r.Findings = s.findings.Count(tx, func(f Finding) bool { return f.DeviceID == d.ID && !f.Ended() })
	r.Openings = s.openings.Count(tx, func(o Opening) bool { return o.DeviceID == d.ID && now.Sub(o.OpenedAt) < 30*24*time.Hour })
	return r, nil
}

// MachineView is everything on a machine page.
type MachineView struct {
	MachineRow
	List     []DeviceRow
	Stops    []StopRow
	Open     []Finding
	Openings []OpeningRow
	History  []audit.Entry
}

// MachineDetail loads a machine page.
func (s *Service) MachineDetail(id int64) (MachineView, error) {
	var v MachineView
	now := time.Now()
	err := s.db.View(func(tx *store.Tx) error {
		m, err := s.machines.Get(tx, id)
		if err != nil {
			return err
		}
		v.MachineRow = s.machineRow(tx, m, now)
		for _, d := range s.devices.List(tx, func(d Device) bool { return d.MachineID == id }) {
			row, err := s.deviceRow(tx, d, now)
			if err != nil {
				return err
			}
			v.List = append(v.List, row)
		}
		if v.Stops, err = s.stopRows(tx, func(x Stop) bool { return x.MachineID == id }, 10); err != nil {
			return err
		}
		v.Open = s.findings.List(tx, func(f Finding) bool { return f.MachineID == id && !f.Ended() })
		sortFindings(v.Open)
		if v.Openings, err = s.openingRows(tx, func(o Opening) bool { return o.MachineID == id }, 10); err != nil {
			return err
		}
		v.History = s.log.For(tx, "machine", id)
		return nil
	})
	return v, err
}

// DeviceView is everything on a device page.
type DeviceView struct {
	DeviceRow
	Tests    []Test
	Permits  []Permit
	Open     []Finding
	Openings []OpeningRow
	Times    []Stop // measured stopping times, newest first
	History  []audit.Entry
}

// DeviceDetail loads a device page.
func (s *Service) DeviceDetail(id int64) (DeviceView, error) {
	var v DeviceView
	err := s.db.View(func(tx *store.Tx) error {
		d, err := s.devices.Get(tx, id)
		if err != nil {
			return err
		}
		if v.DeviceRow, err = s.deviceRow(tx, d, time.Now()); err != nil {
			return err
		}
		v.Tests = s.tests.List(tx, func(t Test) bool { return t.DeviceID == id })
		slices.SortStableFunc(v.Tests, func(a, b Test) int { return b.At.Compare(a.At) })
		v.Permits = s.permits.List(tx, func(p Permit) bool { return p.DeviceID == id })
		slices.Reverse(v.Permits)
		v.Open = s.findings.List(tx, func(f Finding) bool { return f.DeviceID == id && !f.Ended() })
		sortFindings(v.Open)
		if v.Openings, err = s.openingRows(tx, func(o Opening) bool { return o.DeviceID == id }, 15); err != nil {
			return err
		}
		v.Times = s.stops.List(tx, func(x Stop) bool { return x.DeviceID == id && !x.Manual && !x.StoppedAt.IsZero() })
		slices.Reverse(v.Times)
		v.Times = v.Times[:min(len(v.Times), 20)]
		v.History = s.log.For(tx, "device", id)
		return nil
	})
	return v, err
}

// OpeningRow is an opening with its names.
type OpeningRow struct {
	Opening Opening
	Machine Machine
	Device  Device
}

// openingRows returns the newest openings; limit 0 returns all.
func (s *Service) openingRows(tx *store.Tx, keep func(Opening) bool, limit int) ([]OpeningRow, error) {
	list := s.openings.List(tx, keep)
	slices.SortStableFunc(list, func(a, b Opening) int { return b.OpenedAt.Compare(a.OpenedAt) })
	if limit > 0 {
		list = list[:min(len(list), limit)]
	}
	out := make([]OpeningRow, 0, len(list))
	for _, o := range list {
		m, err := s.machines.Get(tx, o.MachineID)
		if err != nil {
			return nil, err
		}
		d, err := s.devices.Get(tx, o.DeviceID)
		if err != nil {
			return nil, err
		}
		out = append(out, OpeningRow{o, m, d})
	}
	return out, nil
}

// Filter selects openings, stops and findings. From is included, To is not.
type Filter struct {
	From, To  time.Time
	MachineID int64
	Key       string // how an opening happened, or a state
	Search    string
}

// Openings lists openings, newest first.
func (s *Service) Openings(f Filter) (out []OpeningRow, err error) {
	err = s.db.View(func(tx *store.Tx) error {
		out, err = s.openingRows(tx, func(o Opening) bool {
			return !o.OpenedAt.Before(f.From) && o.OpenedAt.Before(f.To) && (f.MachineID == 0 || o.MachineID == f.MachineID) && (f.Key == "" || o.How == f.Key)
		}, 0)
		return err
	})
	return out, err
}
