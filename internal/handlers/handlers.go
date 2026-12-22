// Package handlers connects HTTP routes to the interlock log.
package handlers

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"zenvosoft.com/machine-safety-interlock-log/internal/domain"
	"zenvosoft.com/machine-safety-interlock-log/internal/platform/auth"
	"zenvosoft.com/machine-safety-interlock-log/internal/platform/fault"
	"zenvosoft.com/machine-safety-interlock-log/internal/platform/web"
)

type handler struct{ svc *domain.Service }

// Register adds every route and the watch over time limits.
func Register(app *web.App, svc *domain.Service) {
	h := &handler{svc: svc}

	app.Page("GET /dashboard", auth.Viewer, h.overview)
	h.registerMaster(app)

	app.Page("GET /stops", auth.Viewer, h.stopList)
	app.Page("GET /stops.csv", auth.Viewer, h.stopCSV)
	app.Page("GET /stops/{id}", auth.Viewer, h.stopShow)
	app.Page("POST /stops/{id}/explain", auth.Operator, h.explain)
	app.Page("POST /stops/{id}/review", auth.Supervisor, h.review)
	app.Page("GET /machines/{id}/stop", auth.Operator, h.stopNew)
	app.Page("POST /machines/{id}/stop", auth.Operator, h.stopAdd)

	app.Page("GET /openings", auth.Viewer, h.openingList)
	app.Page("GET /openings.csv", auth.Viewer, h.openingCSV)

	app.Page("GET /findings", auth.Viewer, h.findingList)
	app.Page("GET /findings.csv", auth.Viewer, h.findingCSV)
	app.Page("GET /findings/new", auth.Operator, h.findingNew)
	app.Page("POST /findings/new", auth.Operator, h.findingAdd)
	app.Page("GET /findings/{id}", auth.Viewer, h.findingShow)
	app.Page("POST /findings/{id}/assign", auth.Supervisor, h.assign)
	app.Page("POST /findings/{id}/done", auth.Operator, h.done)
	app.Page("POST /findings/{id}/close", auth.Supervisor, h.closeFinding)
	app.Page("POST /findings/{id}/dismiss", auth.Supervisor, h.dismiss)

	app.Page("GET /tests", auth.Viewer, h.testPlan)
	app.Page("GET /devices/{id}/test", auth.Operator, h.testNew)
	app.Page("POST /devices/{id}/test", auth.Operator, h.testAdd)

	app.Page("GET /permits", auth.Viewer, h.permitList)
	app.Page("GET /devices/{id}/permit", auth.Operator, h.permitNew)
	app.Page("POST /devices/{id}/permit", auth.Operator, h.permitAsk)
	app.Page("POST /permits/{id}/approve", auth.Supervisor, h.permitApprove)
	app.Page("POST /permits/{id}/reject", auth.Supervisor, h.permitReject)
	app.Page("POST /permits/{id}/end", auth.Operator, h.permitEnd)

	app.Page("GET /reports", auth.Viewer, h.reports)
	app.Page("GET /reports.csv", auth.Viewer, h.reportCSV)
	app.Page("GET /import", auth.Supervisor, h.importForm)
	app.Page("POST /import", auth.Supervisor, h.importFile)
	app.Page("GET /settings", auth.Supervisor, h.settingsForm)
	app.Page("POST /settings", auth.Supervisor, h.settingsSave)

	app.API("POST /api/v1/signals", auth.Operator, h.apiSignals)
	app.API("GET /api/v1/machines", auth.Viewer, h.apiMachines)
	app.API("GET /api/v1/findings", auth.Viewer, h.apiFindings)

	app.OnStart(func(ctx context.Context) error {
		go func() {
			tick := time.NewTicker(2 * time.Second)
			defer tick.Stop()
			var slow time.Time
			for {
				select {
				case <-ctx.Done():
					return
				case now := <-tick.C:
					all := now.Sub(slow) >= time.Minute
					if all {
						slow = now
					}
					if err := svc.Watch(now, all); err != nil {
						slog.Error("check time limits", "error", err)
					}
				}
			}
		}()
		return nil
	})
}

func path(kind string, id int64) string { return fmt.Sprintf("/%s/%d", kind, id) }

// formFault turns the errors of a small form into one message.
func formFault(f *web.Form) error {
	msgs := make([]string, 0, len(f.Errors))
	for _, m := range f.Errors {
		msgs = append(msgs, m)
	}
	slices.Sort(msgs)
	return fault.Invalid("", "%s", strings.Join(msgs, " "))
}

func queryForm(c *web.Ctx, names ...string) *web.Form {
	values := make(map[string]string, len(names))
	for _, n := range names {
		values[n] = c.Query(n)
	}
	return web.NewForm(values)
}

func exportQuery(c *web.Ctx, names ...string) string {
	q := url.Values{}
	for _, n := range names {
		q.Set(n, c.Query(n))
	}
	return q.Encode()
}

// period reads the dates of a filter. Both days are included and the returned
// end is exclusive.
func period(f *web.Form, days int) (from, to time.Time) {
	from, to = f.Date("from", "From", false), f.Date("to", "To", false)
	if to.IsZero() {
		now := time.Now()
		to = time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	}
	if from.IsZero() {
		from = to.AddDate(0, 0, 1-days)
	}
	if to.Before(from) {
		f.Fail("to", "The end date is before the start date.")
		to = from
	}
	f.Values.Set("from", web.FormatDate(from))
	f.Values.Set("to", web.FormatDate(to))
	return from, to.AddDate(0, 0, 1)
}

// noted runs an action that takes one text and goes back to a page.
func noted(c *web.Ctx, back func(id int64) string, message string, do func(actor string, id int64, note string) error) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	note := f.Text("note", "Text", 1000, false)
	if !f.OK() {
		return formFault(f)
	}
	if err := do(c.Actor(), id, note); err != nil {
		return err
	}
	return c.Redirect(back(id), "ok", message)
}

func to(kind string) func(int64) string { return func(id int64) string { return path(kind, id) } }

func (h *handler) overview(c *web.Ctx) error {
	v, err := h.svc.Overview()
	if err != nil {
		return err
	}
	return c.Render("dashboard", "Overview", v)
}

func (h *handler) machineOptions() ([]web.Option, error) {
	list, err := h.svc.Machines("", true)
	out := make([]web.Option, 0, len(list))
	for _, m := range list {
		out = append(out, web.Option{Value: web.IDString(m.Machine.ID), Label: m.Machine.Label()})
	}
	return out, err
}

// listData is the page data of the filtered lists.
type listData[T any] struct {
	F        *web.Form
	Machines []web.Option
	Keys     []web.Option
	Rows     []T
	Pager    web.Pager
	Export   string
}

// list reads the filter of a list page and loads its rows.
func list[T any](h *handler, c *web.Ctx, name string, keys []web.Option, load func(domain.Filter) ([]T, error)) (listData[T], error) {
	f := queryForm(c, "from", "to", "machine", "key", "q")
	d := listData[T]{F: f, Keys: keys, Export: "/" + name + ".csv?" + exportQuery(c, "from", "to", "machine", "key", "q")}
	var err error
	if d.Machines, err = h.machineOptions(); err != nil {
		return d, err
	}
	filter := domain.Filter{MachineID: f.ID("machine", "Machine", false), Key: f.Choice("key", "Show", keys, false), Search: f.Get("q")}
	filter.From, filter.To = period(f, 30)
	d.Rows, err = load(filter)
	return d, err
}

var stopKeys = []web.Option{{Value: "open", Label: "Cause missing"}, {Value: "review", Label: "Waits for review"}, {Value: "slow", Label: "Stopped too slowly"}, {Value: "nostop", Label: "Did not stop"}}

func (h *handler) stopList(c *web.Ctx) error {
	d, err := list(h, c, "stops", stopKeys, h.svc.Stops)
	if err != nil {
		return err
	}
	d.Rows, d.Pager = web.Paginate(c, d.Rows, 50)
	return c.Render("stops", "Safety stops", d)
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Local().Format("2006-01-02 15:04:05.000")
}

func (h *handler) stopCSV(c *web.Ctx) error {
	d, err := list(h, c, "stops", stopKeys, h.svc.Stops)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(d.Rows))
	for _, r := range d.Rows {
		x := r.Stop
		millis, lost := "", ""
		if !x.StoppedAt.IsZero() && !x.Manual {
			millis = strconv.FormatInt(x.StopTime().Milliseconds(), 10)
		}
		if !x.RestartAt.IsZero() {
			lost = strconv.Itoa(int(x.Lost().Seconds()))
		}
		rows = append(rows, []string{strconv.FormatInt(x.ID, 10), stamp(x.At), r.Machine.Code, r.Device.Code, r.Device.KindText(), millis, strconv.FormatInt(r.Device.StopMillis, 10),
			strconv.FormatBool(x.NoStop), stamp(x.RestartAt), lost, r.Cause.Name, x.Comment, x.Harm, x.ExplainedBy, x.ReviewedBy, x.Review})
	}
	return c.CSV("safety-stops.csv", []string{"Stop", "Time", "Machine", "Device", "Kind", "Stopping time ms", "Permitted ms", "Did not stop", "Restart", "Seconds to restart", "Cause", "Comment", "Harm", "Explained by", "Reviewed by", "Review"}, rows)
}

var harms = []web.Option{{Value: domain.NoHarm, Label: "Nobody was in danger"}, {Value: domain.NearMiss, Label: "Near miss: somebody could have been hurt"}, {Value: domain.Injury, Label: "Somebody was hurt"}}

func (h *handler) causeOptions() ([]web.Option, error) {
	list, err := h.svc.Causes(true)
	out := make([]web.Option, 0, len(list))
	for _, x := range list {
		out = append(out, web.Option{Value: web.IDString(x.ID), Label: x.Name + " (" + strings.ToLower(x.GroupText()) + ")"})
	}
	return out, err
}

func (h *handler) stopShow(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.Stop(id)
	if err != nil {
		return err
	}
	causes, err := h.causeOptions()
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{"cause_id": web.IDString(v.Stop.CauseID), "comment": v.Stop.Comment})
	if v.Stop.ExplainedBy != "" {
		f.Values.Set("harm", v.Stop.Harm)
	}
	return c.Render("stop", fmt.Sprintf("Safety stop %d", id), struct {
		domain.StopView
		F             *web.Form
		Causes, Harms []web.Option
		Mine          bool
	}{v, f, causes, harms, v.Stop.ExplainedBy == c.Actor()})
}

func readExplanation(f *web.Form) domain.Explanation {
	return domain.Explanation{CauseID: f.ID("cause_id", "Cause", true), Comment: f.Text("comment", "Comment", 1000, false), Harm: f.Choice("harm", "Danger", harms, true)}
}

func (h *handler) explain(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	f := c.Form()
	e := readExplanation(f)
	if !f.OK() {
		return formFault(f)
	}
	if err := h.svc.Explain(c.Actor(), id, e); err != nil {
		return err
	}
	return c.Redirect(path("stops", id), "ok", "Cause saved.")
}

func (h *handler) review(c *web.Ctx) error {
	return noted(c, to("stops"), "Review saved.", h.svc.Review)
}

type stopForm struct {
	F                      *web.Form
	V                      domain.MachineView
	Devices, Causes, Harms []web.Option
}

func (h *handler) stopForm(c *web.Ctx, f *web.Form) (stopForm, error) {
	d := stopForm{F: f, Harms: harms}
	id, err := c.PathID()
	if err != nil {
		return d, err
	}
	if d.V, err = h.svc.MachineDetail(id); err != nil {
		return d, err
	}
	for _, x := range d.V.List {
		if x.Device.Active {
			d.Devices = append(d.Devices, web.Option{Value: web.IDString(x.Device.ID), Label: x.Device.Label()})
		}
	}
	d.Causes, err = h.causeOptions()
	return d, err
}

func (h *handler) stopNew(c *web.Ctx) error {
	d, err := h.stopForm(c, web.NewForm(map[string]string{"at": web.FormatDateTime(time.Now())}))
	if err != nil {
		return err
	}
	return c.Render("stop_form", "Write down a safety stop", d)
}

func (h *handler) stopAdd(c *web.Ctx) error {
	f := c.Form()
	d, err := h.stopForm(c, f)
	if err != nil {
		return err
	}
	x := domain.Stop{MachineID: d.V.Machine.ID, DeviceID: f.ID("device_id", "Device", true), At: f.DateTime("at", "Time", true), RestartAt: f.DateTime("restart_at", "Restart", false)}
	e := readExplanation(f)
	if f.OK() {
		id, err := h.svc.RecordStop(c.Actor(), x, e)
		if err == nil {
			return c.Redirect(path("stops", id), "ok", "Safety stop written down.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("stop_form", "Write down a safety stop", d)
}

var openingKeys = []web.Option{{Value: domain.SafetyStop, Label: "Stopped the machine"}, {Value: domain.AtStandstill, Label: "Machine stood still"}, {Value: domain.InSetup, Label: "Setup mode"}, {Value: domain.Bypassed, Label: "Bypassed with permit"}}

func (h *handler) openingList(c *web.Ctx) error {
	d, err := list(h, c, "openings", openingKeys, h.svc.Openings)
	if err != nil {
		return err
	}
	d.Rows, d.Pager = web.Paginate(c, d.Rows, 50)
	return c.Render("openings", "Openings", d)
}

func (h *handler) openingCSV(c *web.Ctx) error {
	d, err := list(h, c, "openings", openingKeys, h.svc.Openings)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(d.Rows))
	for _, r := range d.Rows {
		seconds := ""
		if !r.Opening.ClosedAt.IsZero() {
			seconds = strconv.FormatFloat(r.Opening.Length().Seconds(), 'f', 1, 64)
		}
		rows = append(rows, []string{stamp(r.Opening.OpenedAt), stamp(r.Opening.ClosedAt), seconds, r.Machine.Code, r.Device.Code, r.Device.Name, r.Device.KindText(), r.Opening.HowText(), web.IDString(r.Opening.StopID)})
	}
	return c.CSV("openings.csv", []string{"Opened", "Closed", "Seconds", "Machine", "Device", "Name", "Kind", "Circumstance", "Safety stop"}, rows)
}

func counted(list []domain.Count) []web.Point {
	out := make([]web.Point, 0, len(list))
	for _, c := range list {
		out = append(out, web.Point{Label: c.Label, Value: float64(c.N)})
	}
	return out
}

func (h *handler) reports(c *web.Ctx) error {
	f := queryForm(c, "from", "to")
	from, until := period(f, 30)
	r, err := h.svc.Report(from, until)
	if err != nil {
		return err
	}
	return c.Render("reports", "Reports", struct {
		F                               *web.Form
		R                               domain.Report
		Quiet                           float64
		Causes, Groups, Hours, Findings []web.Point
		Export                          string
	}{f, r, math.Round(r.Quiet()*10) / 10, counted(r.Causes), counted(r.Groups), counted(r.Hours), counted(r.Findings), "/reports.csv?" + exportQuery(c, "from", "to")})
}

func (h *handler) reportCSV(c *web.Ctx) error {
	from, until := period(queryForm(c, "from", "to"), 30)
	r, err := h.svc.Report(from, until)
	if err != nil {
		return err
	}
	rows := make([][]string, 0, len(r.Devices))
	for _, d := range r.Devices {
		rows = append(rows, []string{d.Machine.Code, d.Device.Code, d.Device.Name, d.Device.KindText(), strconv.Itoa(d.Openings), strconv.Itoa(d.Stops), strconv.Itoa(int(d.Lost.Seconds())),
			strconv.FormatInt(d.Mean.Milliseconds(), 10), strconv.FormatInt(d.Longest.Milliseconds(), 10), strconv.FormatInt(d.Device.StopMillis, 10)})
	}
	return c.CSV("devices.csv", []string{"Machine", "Device", "Name", "Kind", "Openings", "Safety stops", "Seconds to restart", "Mean stopping time ms", "Longest stopping time ms", "Permitted ms"}, rows)
}

type importData struct {
	F   *web.Form
	Out *domain.Outcome
}

func (h *handler) importForm(c *web.Ctx) error {
	return c.Render("import", "Import signals", importData{F: web.NewForm(nil)})
}

func (h *handler) importFile(c *web.Ctx) error {
	f := c.Form()
	data, err := c.Upload("file")
	if _, isFault := fault.As(err); err != nil && !isFault {
		return err
	}
	if len(data) == 0 {
		data = []byte(c.R.PostForm.Get("text"))
	}
	signals, err := domain.ParseSignals(data)
	if err == nil {
		var out domain.Outcome
		if out, err = h.svc.Ingest(c.Actor(), "file", signals); err == nil {
			return c.Render("import", "Import signals", importData{F: f, Out: &out})
		}
	}
	if !f.Absorb(err) {
		return err
	}
	return c.RenderInvalid("import", "Import signals", importData{F: f})
}

func (h *handler) settingsForm(c *web.Ctx) error {
	v, err := h.svc.Settings()
	if err != nil {
		return err
	}
	return c.Render("settings", "Limits", web.NewForm(map[string]string{"no_stop": strconv.FormatInt(v.NoStopSeconds, 10), "silent": strconv.FormatInt(v.SilentMinutes, 10), "bypass": strconv.FormatInt(v.BypassHours, 10)}))
}

func (h *handler) settingsSave(c *web.Ctx) error {
	f := c.Form()
	v := domain.Settings{NoStopSeconds: f.Int("no_stop", "Seconds to standstill", 1, 600, true), SilentMinutes: f.Int("silent", "Minutes without a message", 1, 10080, true), BypassHours: f.Int("bypass", "Longest bypass", 1, 720, true)}
	if !f.OK() {
		return c.RenderInvalid("settings", "Limits", f)
	}
	if err := h.svc.SaveSettings(c.Actor(), v); err != nil {
		return err
	}
	return c.Redirect("/settings", "ok", "Limits saved.")
}

func (h *handler) apiSignals(c *web.Ctx) error {
	var in struct {
		Signals []struct {
			At      time.Time `json:"at"`
			Machine string    `json:"machine"`
			Device  string    `json:"device"`
			State   string    `json:"state"`
			Mode    string    `json:"mode"`
		} `json:"signals"`
	}
	if err := c.ReadJSON(&in); err != nil {
		return err
	}
	signals := make([]domain.Signal, 0, len(in.Signals))
	for _, x := range in.Signals {
		signals = append(signals, domain.Signal{At: x.At, Machine: x.Machine, Device: x.Device, State: x.State, Mode: x.Mode})
	}
	out, err := h.svc.Ingest(c.Actor(), "api", signals)
	if err != nil {
		return err
	}
	return c.JSON(200, out)
}

func (h *handler) apiMachines(c *web.Ctx) error {
	list, err := h.svc.Machines(c.Query("q"), false)
	if err != nil {
		return err
	}
	type device struct {
		Code  string    `json:"code"`
		State string    `json:"state"`
		Since time.Time `json:"since"`
	}
	type row struct {
		Machine      string   `json:"machine"`
		Name         string   `json:"name"`
		Known        bool     `json:"known"`
		Running      bool     `json:"running"`
		Mode         string   `json:"mode"`
		Silent       bool     `json:"silent"`
		Bypassed     int      `json:"bypassed"`
		OverdueTests int      `json:"overdue_tests"`
		Findings     int      `json:"findings"`
		Critical     int      `json:"critical"`
		NotAtRest    []device `json:"not_at_rest"`
	}
	out := make([]row, 0, len(list))
	for _, m := range list {
		r := row{m.Machine.Code, m.Machine.Name, m.Machine.Known, m.Machine.Running, m.Machine.Mode, m.Silent, m.Bypassed, m.Tests, m.Findings, m.Critical, []device{}}
		for _, d := range m.OpenNow {
			r.NotAtRest = append(r.NotAtRest, device{d.Code, d.State, d.Since})
		}
		out = append(out, r)
	}
	return c.JSON(200, map[string]any{"machines": out})
}

func (h *handler) apiFindings(c *web.Ctx) error {
	list, err := h.svc.Findings(domain.Filter{})
	if err != nil {
		return err
	}
	type row struct {
		ID       int64     `json:"id"`
		Machine  string    `json:"machine"`
		Device   string    `json:"device,omitempty"`
		Kind     string    `json:"kind"`
		Severity string    `json:"severity"`
		Status   string    `json:"status"`
		Detail   string    `json:"detail"`
		Count    int64     `json:"count"`
		LastAt   time.Time `json:"last_at"`
	}
	out := make([]row, 0, len(list))
	for _, r := range list {
		f := r.Finding
		out = append(out, row{f.ID, r.Machine.Code, r.Device.Code, f.Kind, f.Severity, f.Status, f.Detail, f.Count, f.LastAt})
	}
	return c.JSON(200, map[string]any{"findings": out})
}
