package handlers

import (
	"fmt"
	"strconv"
	"time"

	"zenvosoft.com/machine-safety-interlock-log/internal/domain"
	"zenvosoft.com/machine-safety-interlock-log/internal/platform/web"
)

var findingKeys = []web.Option{{Value: domain.FindingOpen, Label: "Open"}, {Value: domain.FindingAssigned, Label: "Assigned"}, {Value: domain.FindingDone, Label: "Done, not confirmed"},
	{Value: domain.FindingClosed, Label: "Closed"}, {Value: domain.FindingDismissed, Label: "Dismissed"}, {Value: "all", Label: "All"}}

func (h *handler) findingList(c *web.Ctx) error {
	d, err := list(h, c, "findings", findingKeys, h.svc.Findings)
	if err != nil {
		return err
	}
	d.Rows, d.Pager = web.Paginate(c, d.Rows, 50)
	return c.Render("findings", "Findings", struct {
		listData[domain.FindingRow]
		Now time.Time
	}{d, time.Now()})
}

func (h *handler) findingCSV(c *web.Ctx) error {
	d, err := list(h, c, "findings", findingKeys, h.svc.Findings)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(d.Rows))
	for _, r := range d.Rows {
		f := r.Finding
		rows = append(rows, []string{strconv.FormatInt(f.ID, 10), f.KindText(), f.Severity, f.Status, r.Machine.Code, r.Device.Code, f.Detail, stamp(f.FirstAt), stamp(f.LastAt), strconv.FormatInt(f.Count, 10),
			f.Owner, f.Action, web.FormatDate(f.Due), f.DoneBy, f.DoneNote, f.ClosedBy, f.CloseNote})
	}
	return c.CSV("findings.csv", []string{"Finding", "Kind", "Severity", "State", "Machine", "Device", "Detail", "First", "Last", "Count", "Owner", "Action", "Due", "Done by", "Done", "Ended by", "Ending note"}, rows)
}

func (h *handler) findingShow(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.Finding(id)
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{"owner": v.Finding.Owner, "action": v.Finding.Action, "due": web.FormatDate(v.Finding.Due)})
	return c.Render("finding", fmt.Sprintf("Finding %d", id), struct {
		domain.FindingView
		F    *web.Form
		Mine bool
		Late bool
	}{v, f, v.Finding.DoneBy == c.Actor(), v.Finding.Late(time.Now())})
}

var (
	reportKinds = []web.Option{{Value: domain.Defeated, Label: "A device is defeated or damaged"}, {Value: domain.OtherFinding, Label: "Something else is unsafe"}}
	severities  = []web.Option{{Value: domain.Critical, Label: "Critical: people can get hurt now"}, {Value: domain.Major, Label: "Major: protection is weakened"}, {Value: domain.Minor, Label: "Minor"}}
)

type findingForm struct {
	F                                    *web.Form
	Machines, Devices, Kinds, Severities []web.Option
}

func (h *handler) findingForm(f *web.Form) (findingForm, error) {
	d := findingForm{F: f, Kinds: reportKinds, Severities: severities}
	rows, err := h.svc.Machines("", false)
	if err != nil {
		return d, err
	}
	for _, m := range rows {
		d.Machines = append(d.Machines, web.Option{Value: web.IDString(m.Machine.ID), Label: m.Machine.Label()})
		v, err := h.svc.MachineDetail(m.Machine.ID)
		if err != nil {
			return d, err
		}
		for _, x := range v.List {
			if x.Device.Active {
				d.Devices = append(d.Devices, web.Option{Value: web.IDString(x.Device.ID), Label: m.Machine.Code + ": " + x.Device.Label()})
			}
		}
	}
	return d, nil
}

func (h *handler) findingNew(c *web.Ctx) error {
	d, err := h.findingForm(queryForm(c, "machine_id", "device_id"))
	if err != nil {
		return err
	}
	return c.Render("finding_form", "Report a finding", d)
}

func (h *handler) findingAdd(c *web.Ctx) error {
	f := c.Form()
	x := domain.Finding{MachineID: f.ID("machine_id", "Machine", true), DeviceID: f.ID("device_id", "Device", false), Kind: f.Choice("kind", "What you found", reportKinds, true),
		Severity: f.Choice("severity", "Severity", severities, true), Detail: f.Text("detail", "Description", 1000, true)}
	if f.OK() {
		id, err := h.svc.ReportFinding(c.Actor(), x)
		if err == nil {
			return c.Redirect(path("findings", id), "ok", "Thank you. The finding is on the list of the safety officer.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	d, err := h.findingForm(f)
	if err != nil {
		return err
	}
	return c.RenderInvalid("finding_form", "Report a finding", d)
}

func (h *handler) assign(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	owner, action, due := f.Text("owner", "Who", 80, true), f.Text("action", "Action", 1000, true), f.Date("due", "Until", true)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.Assign(c.Actor(), id, owner, action, due); err != nil {
		return err
	}
	return c.Redirect(path("findings", id), "ok", "Action assigned.")
}

func (h *handler) done(c *web.Ctx) error {
	return noted(c, to("findings"), "Saved. Another person must confirm it.", h.svc.Done)
}

func (h *handler) closeFinding(c *web.Ctx) error {
	return noted(c, to("findings"), "Finding closed.", h.svc.CloseFinding)
}

func (h *handler) dismiss(c *web.Ctx) error {
	return noted(c, to("findings"), "Finding dismissed.", h.svc.Dismiss)
}

func (h *handler) testPlan(c *web.Ctx) error {
	f := queryForm(c, "days")
	days := f.Int("days", "Days", 0, 3650, false)
	if f.Get("days") == "" || !f.OK() {
		days = 30
		f = web.NewForm(map[string]string{"days": "30"})
	}
	rows, err := h.svc.TestPlan(int(days))
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, rows, 50)
	return c.Render("tests", "Function tests", struct {
		F     *web.Form
		Rows  []domain.DeviceRow
		Pager web.Pager
	}{f, items, pager})
}

type deviceAction struct {
	F     *web.Form
	V     domain.DeviceView
	Hours int64
}

func (h *handler) testNew(c *web.Ctx) error {
	v, err := h.device(c)
	if err != nil {
		return err
	}
	return c.Render("test", "Function test of "+v.Device.Code, deviceAction{F: web.NewForm(map[string]string{"at": web.FormatDateTime(time.Now())}), V: v})
}

func (h *handler) testAdd(c *web.Ctx) error {
	v, err := h.device(c)
	if err != nil {
		return err
	}
	f := c.Form()
	t := domain.Test{DeviceID: v.Device.ID, At: f.DateTime("at", "Time", true), Stops: f.Bool("stops"), NoRestart: f.Bool("no_restart"), Undamaged: f.Bool("undamaged"), NotDefeated: f.Bool("not_defeated"),
		MeasuredMsec: f.Int("measured", "Measured stopping time", 0, 600000, false), Note: f.Text("note", "Note", 1000, false)}
	if f.OK() {
		passed, err := h.svc.RecordTest(c.Actor(), t)
		if err == nil {
			if passed {
				return c.Redirect(path("devices", v.Device.ID), "ok", "Function test passed.")
			}
			// The page of the device shows the finding, so no error text here.
			return c.Redirect(path("devices", v.Device.ID), "", "")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("test", "Function test of "+v.Device.Code, deviceAction{F: f, V: v})
}

func (h *handler) permitList(c *web.Ctx) error {
	f := queryForm(c, "all")
	rows, err := h.svc.Permits(f.Get("all") != "")
	if err != nil {
		return err
	}
	items, pager := web.Paginate(c, rows, 50)
	return c.Render("permits", "Bypass permits", struct {
		F     *web.Form
		Show  []web.Option
		Rows  []domain.PermitRow
		Pager web.Pager
		Me    string
	}{f, []web.Option{{Value: "all", Label: "All permits"}}, items, pager, c.Actor()})
}

func (h *handler) permitForm(c *web.Ctx, f *web.Form) (deviceAction, error) {
	v, err := h.device(c)
	if err != nil {
		return deviceAction{}, err
	}
	set, err := h.svc.Settings()
	return deviceAction{f, v, set.BypassHours}, err
}

func (h *handler) permitNew(c *web.Ctx) error {
	d, err := h.permitForm(c, web.NewForm(nil))
	if err != nil {
		return err
	}
	return c.Render("permit_form", "Ask for a bypass of "+d.V.Device.Code, d)
}

func (h *handler) permitAsk(c *web.Ctx) error {
	f := c.Form()
	d, err := h.permitForm(c, f)
	if err != nil {
		return err
	}
	p := domain.Permit{DeviceID: d.V.Device.ID, Hours: f.Int("hours", "Hours", 1, 720, true), Reason: f.Text("reason", "Reason", 1000, true), Measures: f.Text("measures", "Protection meanwhile", 1000, true)}
	if f.OK() {
		_, err := h.svc.AskPermit(c.Actor(), p)
		if err == nil {
			return c.Redirect("/permits", "ok", "Request saved. The device must not be bypassed before a safety officer agrees.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("permit_form", "Ask for a bypass of "+d.V.Device.Code, d)
}

func permits(int64) string { return "/permits" }

func (h *handler) permitApprove(c *web.Ctx) error {
	return noted(c, permits, "Bypass permitted. The time runs from now.", h.svc.ApprovePermit)
}

func (h *handler) permitReject(c *web.Ctx) error {
	return noted(c, permits, "Bypass refused.", h.svc.RejectPermit)
}

func (h *handler) permitEnd(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	if err := h.svc.EndPermit(c.Actor(), id); err != nil {
		return err
	}
	return c.Redirect("/permits", "ok", "Bypass ended. Record a function test before production goes on.")
}
