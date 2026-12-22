package domain

import (
	"cmp"
	"encoding/csv"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"zenvosoft.com/machine-safety-interlock-log/internal/platform/fault"
	"zenvosoft.com/machine-safety-interlock-log/internal/platform/store"
)

// MaxSignals is the largest number of signals in one message or file.
const MaxSignals = 20000

const (
	aheadLimit   = 2 * time.Minute // a signal from the future means a wrong clock
	flickerShort = time.Second
	flickerCount = 5
	flickerSpan  = time.Hour
)

// Signal is one message of a safety controller. Device is empty for signals
// about the movement of the machine.
type Signal struct {
	At      time.Time
	Machine string
	Device  string
	State   string
	Mode    string
}

// Outcome says what happened to the signals of a message.
type Outcome struct {
	Accepted int      `json:"accepted"` // changed something
	Repeated int      `json:"repeated"` // the state was known already
	Late     int      `json:"late"`     // older than the last signal of the machine
	Future   int      `json:"future"`   // the clock of the sender is wrong
	Unknown  []string `json:"unknown"`  // machine, device or state that does not exist here
	Findings int      `json:"findings"` // new or repeated findings
}

// engine works on copies of machines and devices and writes them back once.
type engine struct {
	s        *Service
	tx       *store.Tx
	actor    string
	set      Settings
	machines map[int64]*Machine
	devices  map[int64]*Device
	out      Outcome
}

func (s *Service) engine(tx *store.Tx, actor string) *engine {
	e := &engine{s: s, tx: tx, actor: actor, set: s.rules(tx), machines: map[int64]*Machine{}, devices: map[int64]*Device{}}
	for _, m := range s.machines.List(tx, nil) {
		e.machines[m.ID] = &m
	}
	for _, d := range s.devices.List(tx, nil) {
		e.devices[d.ID] = &d
	}
	return e
}

func (e *engine) save(machines, devices map[int64]bool) error {
	for id := range machines {
		if err := e.s.machines.Update(e.tx, e.machines[id]); err != nil {
			return err
		}
	}
	for id := range devices {
		if err := e.s.devices.Update(e.tx, e.devices[id]); err != nil {
			return err
		}
	}
	return nil
}

// rank orders signals with the same time: a device opens before the machine
// stops, and closes before the machine starts.
func rank(state string) int {
	return slices.Index([]string{Fault, Open, Stopped, Closed, Running, Alive}, state)
}

// Ingest takes signals from a gateway or a file. Signals are worked through in
// the order of their time. Repeated signals do no harm, so a gateway may send
// a message again when it got no answer.
func (s *Service) Ingest(actor, source string, in []Signal) (Outcome, error) {
	if len(in) == 0 {
		return Outcome{}, fault.Invalid("", "There are no signals.")
	}
	if len(in) > MaxSignals {
		return Outcome{}, fault.Invalid("", "Send at most %d signals at once.", MaxSignals)
	}
	now := time.Now().UTC()
	in = slices.Clone(in)
	for i := range in {
		if in[i].At.IsZero() {
			in[i].At = now
		}
		in[i].At = in[i].At.UTC()
		in[i].State = strings.ToLower(strings.TrimSpace(in[i].State))
		in[i].Mode = strings.ToLower(strings.TrimSpace(in[i].Mode))
	}
	slices.SortStableFunc(in, func(a, b Signal) int { return cmp.Or(a.At.Compare(b.At), cmp.Compare(rank(a.State), rank(b.State))) })
	var out Outcome
	err := s.db.Update(func(tx *store.Tx) error {
		e := s.engine(tx, actor)
		e.out.Unknown = []string{}
		machineByCode := map[string]*Machine{}
		for _, m := range e.machines {
			machineByCode[strings.ToLower(m.Code)] = m
		}
		deviceByCode := map[string]*Device{}
		for _, d := range e.devices {
			deviceByCode[fmt.Sprint(d.MachineID, " ", strings.ToLower(d.Code))] = d
		}
		touchedM, touchedD := map[int64]bool{}, map[int64]bool{}
		unknown := func(text string) {
			if !slices.Contains(e.out.Unknown, text) && len(e.out.Unknown) < 20 {
				e.out.Unknown = append(e.out.Unknown, text)
			}
		}
		for _, x := range in {
			m := machineByCode[strings.ToLower(strings.TrimSpace(x.Machine))]
			if m == nil || !m.Active {
				unknown("machine " + x.Machine)
				continue
			}
			var d *Device
			if x.Device != "" {
				if d = deviceByCode[fmt.Sprint(m.ID, " ", strings.ToLower(strings.TrimSpace(x.Device)))]; d == nil || !d.Active {
					unknown("device " + x.Machine + " " + x.Device)
					continue
				}
			}
			isDevice := x.State == Open || x.State == Closed || x.State == Fault
			isMachine := x.State == Running || x.State == Stopped || x.State == Alive
			if (d != nil) != isDevice || (d == nil) != isMachine || (x.Mode != "" && x.Mode != Auto && x.Mode != Setup) {
				unknown(strings.TrimSpace("state " + x.State + " " + x.Mode))
				continue
			}
			if x.At.After(now.Add(aheadLimit)) {
				e.out.Future++
				continue
			}
			if now.Sub(m.ContactAt) > time.Minute {
				m.ContactAt = now
				touchedM[m.ID] = true
			}
			if x.State == Alive {
				e.out.Repeated++
				continue
			}
			if x.At.Before(m.LastAt) {
				e.out.Late++
				continue
			}
			before := e.out.Accepted
			var err error
			if d != nil {
				err = e.device(m, d, x)
			} else {
				err = e.movement(m, x)
			}
			if err != nil {
				return err
			}
			if e.out.Accepted > before {
				m.LastAt = x.At
				touchedM[m.ID] = true
				if d != nil {
					touchedD[d.ID] = true
				}
			} else {
				e.out.Repeated++
			}
		}
		if err := e.save(touchedM, touchedD); err != nil {
			return err
		}
		out = e.out
		if out.Accepted == 0 {
			return nil
		}
		return s.log.Add(tx, actor, "sent signals", source, 0, fmt.Sprintf("%d accepted, %d repeated, %d too old, %d findings", out.Accepted, out.Repeated, out.Late, out.Findings))
	})
	return out, err
}

func (e *engine) bypassed(deviceID int64) bool {
	_, ok := e.s.permits.First(e.tx, func(p Permit) bool { return p.DeviceID == deviceID && p.Status == PermitActive })
	return ok
}

// device works on open, closed and fault.
func (e *engine) device(m *Machine, d *Device, x Signal) error {
	if err := e.pending(m, x.At); err != nil {
		return err
	}
	if d.State == x.State {
		return nil
	}
	e.out.Accepted++
	switch x.State {
	case Fault:
		d.State, d.Since = Fault, x.At
		return e.find(Finding{MachineID: m.ID, DeviceID: d.ID, Kind: DeviceFault, Severity: Major, LastAt: x.At,
			Detail: d.Label() + " reports a fault, for example two channels that do not agree"})
	case Open:
		if d.OpeningID != 0 { // a fault was reported while the device was open
			d.State, d.Since = Open, x.At
			return nil
		}
		o := Opening{MachineID: m.ID, DeviceID: d.ID, OpenedAt: x.At, How: AtStandstill, StopID: m.StopID}
		switch {
		case !m.Running:
		case e.bypassed(d.ID):
			o.How, o.StopID = Bypassed, 0
		case m.Mode == Setup && d.SetupAllowed:
			o.How, o.StopID = InSetup, 0
		default:
			o.How = SafetyStop
			// A second device that opens before standstill belongs to the same
			// stop, unless the machine ignored that one.
			fresh := m.StopID == 0
			if !fresh {
				st, err := e.s.stops.Get(e.tx, m.StopID)
				if err != nil {
					return err
				}
				fresh = st.NoStop
			}
			if fresh {
				st := Stop{MachineID: m.ID, DeviceID: d.ID, At: x.At, Harm: NoHarm, NeedsReview: d.Kind == EStop}
				if err := e.s.stops.Insert(e.tx, &st); err != nil {
					return err
				}
				m.StopID, o.StopID = st.ID, st.ID
			}
		}
		if err := e.s.openings.Insert(e.tx, &o); err != nil {
			return err
		}
		d.State, d.Since, d.OpeningID = Open, x.At, o.ID
		return nil
	}
	id := d.OpeningID
	d.State, d.Since, d.OpeningID = Closed, x.At, 0
	if id == 0 {
		return nil
	}
	o, err := e.s.openings.Get(e.tx, id)
	if err != nil {
		return err
	}
	o.ClosedAt = x.At
	if err := e.s.openings.Update(e.tx, &o); err != nil {
		return err
	}
	if o.Length() >= flickerShort {
		return nil
	}
	short := e.s.openings.Count(e.tx, func(y Opening) bool {
		return y.DeviceID == d.ID && !y.ClosedAt.IsZero() && y.Length() < flickerShort && x.At.Sub(y.OpenedAt) <= flickerSpan
	})
	if short < flickerCount {
		return nil
	}
	return e.find(Finding{MachineID: m.ID, DeviceID: d.ID, Kind: Flicker, Severity: Minor, LastAt: x.At,
		Detail: fmt.Sprintf("%s opened %d times for less than one second within one hour. Check the adjustment and the wiring", d.Label(), short)})
}

// movement works on running and stopped.
func (e *engine) movement(m *Machine, x Signal) error {
	mode := x.Mode
	if mode == "" {
		if mode = m.Mode; mode == "" {
			mode = Auto
		}
	}
	if x.State == Stopped {
		if m.Known && !m.Running {
			return nil
		}
		e.out.Accepted++
		if m.RunID != 0 {
			r, err := e.s.runs.Get(e.tx, m.RunID)
			if err != nil {
				return err
			}
			r.To = x.At
			if err := e.s.runs.Update(e.tx, &r); err != nil {
				return err
			}
		}
		m.Known, m.Running, m.Mode, m.Since, m.RunID = true, false, mode, x.At, 0
		if m.StopID == 0 {
			return nil
		}
		return e.standstill(m, x.At)
	}
	if err := e.pending(m, x.At); err != nil {
		return err
	}
	if m.Running && m.Mode == mode {
		return nil
	}
	e.out.Accepted++
	if !m.Running {
		r := Run{MachineID: m.ID, From: x.At}
		if err := e.s.runs.Insert(e.tx, &r); err != nil {
			return err
		}
		m.RunID, m.Since = r.ID, x.At
		if m.StopID != 0 {
			st, err := e.s.stops.Get(e.tx, m.StopID)
			if err != nil {
				return err
			}
			st.RestartAt = x.At
			if err := e.s.stops.Update(e.tx, &st); err != nil {
				return err
			}
			m.StopID = 0
		}
	}
	m.Known, m.Running, m.Mode = true, true, mode
	var open []*Device
	for _, d := range e.devices {
		if d.MachineID == m.ID && d.Active && d.State == Open && !(mode == Setup && d.SetupAllowed) && !e.bypassed(d.ID) {
			open = append(open, d)
		}
	}
	slices.SortFunc(open, func(a, b *Device) int { return cmp.Compare(a.ID, b.ID) })
	for _, d := range open {
		if err := e.find(Finding{MachineID: m.ID, DeviceID: d.ID, Kind: RanOpen, Severity: Critical, LastAt: x.At,
			Detail: fmt.Sprintf("%s started to run while %s was %s", m.Code, d.Label(), strings.ToLower(d.StateText()))}); err != nil {
			return err
		}
	}
	return nil
}

// standstill completes the safety stop with its stopping time.
func (e *engine) standstill(m *Machine, at time.Time) error {
	st, err := e.s.stops.Get(e.tx, m.StopID)
	if err != nil || !st.StoppedAt.IsZero() {
		return err
	}
	st.StoppedAt = at
	limit := time.Duration(e.set.NoStopSeconds) * time.Second
	if st.NoStop && st.StopTime() <= limit {
		// The watch did not see the standstill because the message came late.
		st.NoStop, st.NeedsReview = false, e.devices[st.DeviceID].Kind == EStop || st.Harm != NoHarm
		if err := e.withdraw(st); err != nil {
			return err
		}
	}
	if !st.NoStop && st.StopTime() > limit {
		if err := e.noStop(m, st, at, fmt.Sprintf("standstill came after %s", st.StopTime())); err != nil {
			return err
		}
		if st, err = e.s.stops.Get(e.tx, st.ID); err != nil {
			return err
		}
		st.StoppedAt = at
	}
	d := e.devices[st.DeviceID]
	allowed := time.Duration(d.StopMillis) * time.Millisecond
	if !st.NoStop && allowed > 0 && st.StopTime() > allowed {
		st.Slow, st.NeedsReview = true, true
		if err := e.find(Finding{MachineID: m.ID, DeviceID: d.ID, StopID: st.ID, Kind: TooSlow, Severity: Critical, LastAt: at,
			Detail: fmt.Sprintf("%s needed %d ms to standstill after %s, permitted are %d ms", m.Code, st.StopTime().Milliseconds(), d.Label(), d.StopMillis)}); err != nil {
			return err
		}
	}
	return e.s.stops.Update(e.tx, &st)
}

// withdraw ends the finding of a stop that was in time after all, unless
// somebody works on it or it was found for other stops too.
func (e *engine) withdraw(st Stop) error {
	f, ok := e.s.findings.First(e.tx, func(f Finding) bool {
		return f.Kind == DidNotStop && f.StopID == st.ID && f.Status == FindingOpen && f.Count == 1
	})
	if !ok {
		return nil
	}
	f.Status, f.ClosedBy, f.ClosedAt = FindingDismissed, "system", time.Now().UTC()
	f.CloseNote = fmt.Sprintf("The standstill signal arrived late. The machine stopped after %d ms.", st.StopTime().Milliseconds())
	if err := e.s.findings.Update(e.tx, &f); err != nil {
		return err
	}
	return e.s.log.Add(e.tx, e.actor, "dismissed", "finding", f.ID, f.CloseNote)
}

func (e *engine) noStop(m *Machine, st Stop, at time.Time, why string) error {
	st.NoStop, st.NeedsReview = true, true
	if err := e.s.stops.Update(e.tx, &st); err != nil {
		return err
	}
	return e.find(Finding{MachineID: m.ID, DeviceID: st.DeviceID, StopID: st.ID, Kind: DidNotStop, Severity: Critical, LastAt: at,
		Detail: fmt.Sprintf("%s was running, %s asked for a stop at %s: %s", m.Code, e.devices[st.DeviceID].Label(), st.At.Local().Format("2 Jan 15:04:05.000"), why)})
}

// pending finds a safety stop without standstill at the time t.
func (e *engine) pending(m *Machine, t time.Time) error {
	if m.StopID == 0 || !m.Running {
		return nil
	}
	st, err := e.s.stops.Get(e.tx, m.StopID)
	if err != nil || st.NoStop || !st.StoppedAt.IsZero() || t.Sub(st.At) <= time.Duration(e.set.NoStopSeconds)*time.Second {
		return err
	}
	return e.noStop(m, st, t, fmt.Sprintf("no standstill after %d seconds", e.set.NoStopSeconds))
}

// find adds a finding. While the same finding for the same device is not
// ended, only its count goes up.
func (e *engine) find(f Finding) error {
	e.out.Findings++
	return e.s.find(e.tx, e.actor, f)
}

func (s *Service) find(tx *store.Tx, actor string, f Finding) error {
	old, again := s.findings.First(tx, func(x Finding) bool {
		return x.Kind == f.Kind && x.DeviceID == f.DeviceID && x.MachineID == f.MachineID && !x.Ended() && f.ReportedBy == ""
	})
	if again {
		old.Count++
		old.LastAt, old.Detail = f.LastAt, f.Detail
		if f.StopID != 0 {
			old.StopID = f.StopID
		}
		if old.Status == FindingDone { // the action did not help
			old.Status = FindingAssigned
		}
		if err := s.findings.Update(tx, &old); err != nil {
			return err
		}
		return s.log.Add(tx, actor, "found again", "finding", old.ID, f.Detail)
	}
	f.Status, f.Count, f.FirstAt = FindingOpen, 1, f.LastAt
	if err := s.findings.Insert(tx, &f); err != nil {
		return err
	}
	return s.log.Add(tx, actor, "found", "finding", f.ID, f.KindText()+": "+f.Detail)
}

// runTime adds up the running time of a machine between two times.
func (s *Service) runTime(tx *store.Tx, machineID int64, from, to time.Time) time.Duration {
	var sum time.Duration
	for _, r := range s.runs.List(tx, func(r Run) bool { return r.MachineID == machineID && r.From.Before(to) }) {
		a, b := r.From, r.To
		if b.IsZero() || b.After(to) {
			b = to
		}
		if a.Before(from) {
			a = from
		}
		if b.After(a) {
			sum += b.Sub(a)
		}
	}
	return sum
}

// overdue lists what became wrong only because time went by. slow includes the
// checks that are needed only now and then.
func (s *Service) overdue(tx *store.Tx, now time.Time, slow bool) (stops []Machine, found []Finding) {
	limit := time.Duration(s.rules(tx).NoStopSeconds) * time.Second
	for _, m := range s.machines.List(tx, func(m Machine) bool { return m.Active }) {
		if m.StopID != 0 && m.Running {
			if st, err := s.stops.Get(tx, m.StopID); err == nil && !st.NoStop && st.StoppedAt.IsZero() && now.Sub(st.At) > limit {
				stops = append(stops, m)
			}
		}
	}
	if !slow {
		return stops, nil
	}
	has := func(kind string, deviceID int64) bool {
		_, ok := s.findings.First(tx, func(f Finding) bool { return f.Kind == kind && f.DeviceID == deviceID && !f.Ended() })
		return ok
	}
	for _, p := range s.permits.List(tx, func(p Permit) bool { return p.Late(now) }) {
		if d, err := s.devices.Get(tx, p.DeviceID); err == nil && !has(BypassLate, d.ID) {
			found = append(found, Finding{MachineID: d.MachineID, DeviceID: d.ID, Kind: BypassLate, Severity: Major, LastAt: now,
				Detail: fmt.Sprintf("the bypass of %s should have ended on %s", d.Label(), p.Until.Local().Format("2 Jan 15:04"))})
		}
	}
	for _, d := range s.devices.List(tx, func(d Device) bool {
		return d.Active && d.State == Closed && d.ExpectHours > 0 && now.Sub(d.Since) > time.Duration(d.ExpectHours)*time.Hour
	}) {
		from := d.Since
		// A dismissed or closed finding starts the count again.
		for _, f := range s.findings.List(tx, func(f Finding) bool { return f.Kind == NoChange && f.DeviceID == d.ID && f.Ended() }) {
			if f.ClosedAt.After(from) {
				from = f.ClosedAt
			}
		}
		if ran := s.runTime(tx, d.MachineID, from, now); ran > time.Duration(d.ExpectHours)*time.Hour && !has(NoChange, d.ID) {
			found = append(found, Finding{MachineID: d.MachineID, DeviceID: d.ID, Kind: NoChange, Severity: Major, LastAt: now,
				Detail: fmt.Sprintf("%s did not change during %.0f running hours, expected is a change every %d hours. Look whether it is defeated", d.Label(), ran.Hours(), d.ExpectHours)})
		}
	}
	return stops, found
}

// Watch turns overdue things into findings. It writes only when there is
// something to write.
func (s *Service) Watch(now time.Time, slow bool) error {
	var work bool
	err := s.db.View(func(tx *store.Tx) error {
		stops, found := s.overdue(tx, now, slow)
		work = len(stops)+len(found) > 0
		return nil
	})
	if err != nil || !work {
		return err
	}
	return s.db.Update(func(tx *store.Tx) error {
		stops, found := s.overdue(tx, now, slow)
		e := s.engine(tx, "system")
		for _, m := range stops {
			if err := e.pending(e.machines[m.ID], now); err != nil {
				return err
			}
		}
		for _, f := range found {
			if err := s.find(tx, "system", f); err != nil {
				return err
			}
		}
		return nil
	})
}

var timeLayouts = []string{time.RFC3339Nano, "2006-01-02 15:04:05.999", "2006-01-02T15:04:05.999", "02.01.2006 15:04:05.999"}

// ParseSignals reads a log file with the columns time, machine, device, state
// and mode. Times without a zone are local times of the server.
func ParseSignals(data []byte) ([]Signal, error) {
	text := strings.TrimPrefix(string(data), "\ufeff")
	if strings.TrimSpace(text) == "" {
		return nil, fault.Invalid("file", "Choose a file or paste lines.")
	}
	if !utf8.ValidString(text) {
		return nil, fault.Invalid("file", "The file must be text in UTF-8.")
	}
	r := csv.NewReader(strings.NewReader(text))
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true
	if first, _, _ := strings.Cut(strings.TrimSpace(text), "\n"); strings.Contains(first, ";") {
		r.Comma = ';'
	}
	rows, err := r.ReadAll()
	if err != nil {
		return nil, fault.Invalid("file", "The file could not be read: %v", err)
	}
	var out []Signal
	for i, row := range rows {
		if len(row) < 4 {
			return nil, fault.Invalid("file", "Line %d needs time, machine, device and state. Nothing was imported.", i+1)
		}
		if i == 0 && same(row[0], "time") {
			continue
		}
		x := Signal{Machine: strings.TrimSpace(row[1]), Device: strings.TrimSpace(row[2]), State: row[3]}
		if len(row) > 4 {
			x.Mode = row[4]
		}
		stamp := strings.TrimSpace(row[0])
		for _, layout := range timeLayouts {
			if t, err := time.ParseInLocation(layout, strings.Replace(stamp, ",", ".", 1), time.Local); err == nil {
				x.At = t
				break
			}
		}
		if x.At.IsZero() {
			return nil, fault.Invalid("file", "Line %d: %q is not a time such as 2026-05-31 14:05:12.340. Nothing was imported.", i+1, stamp)
		}
		out = append(out, x)
	}
	if len(out) == 0 {
		return nil, fault.Invalid("file", "The file has no signals.")
	}
	return out, nil
}
