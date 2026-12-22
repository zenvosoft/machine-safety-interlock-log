package handlers

import (
	"strconv"

	"zenvosoft.com/machine-safety-interlock-log/internal/domain"
	"zenvosoft.com/machine-safety-interlock-log/internal/platform/auth"
	"zenvosoft.com/machine-safety-interlock-log/internal/platform/web"
)

func (h *handler) registerMaster(app *web.App) {
	app.Page("GET /machines", auth.Viewer, h.machineList)
	app.Page("GET /machines/new", auth.Supervisor, h.machineNew)
	app.Page("POST /machines/new", auth.Supervisor, h.machineSave)
	app.Page("GET /machines/{id}", auth.Viewer, h.machineShow)
	app.Page("GET /machines/{id}/edit", auth.Supervisor, h.machineEdit)
	app.Page("POST /machines/{id}/edit", auth.Supervisor, h.machineSave)
	app.Page("GET /machines/{id}/device", auth.Supervisor, h.deviceNew)
	app.Page("POST /machines/{id}/device", auth.Supervisor, h.deviceAdd)
	app.Page("GET /devices/{id}", auth.Viewer, h.deviceShow)
	app.Page("GET /devices/{id}/edit", auth.Supervisor, h.deviceEdit)
	app.Page("POST /devices/{id}/edit", auth.Supervisor, h.deviceSave)
	app.Page("GET /causes", auth.Supervisor, h.causeList)
	app.Page("POST /causes/usual", auth.Supervisor, h.causeUsual)
	app.Page("GET /causes/new", auth.Supervisor, h.causeNew)
	app.Page("POST /causes/new", auth.Supervisor, h.causeSave)
	app.Page("GET /causes/{id}/edit", auth.Supervisor, h.causeEdit)
	app.Page("POST /causes/{id}/edit", auth.Supervisor, h.causeSave)
}

func options(kinds []domain.Kind) []web.Option {
	out := make([]web.Option, 0, len(kinds))
	for _, k := range kinds {
		out = append(out, web.Option{Value: k.Key, Label: k.Name})
	}
	return out
}

type simpleForm struct {
	F       *web.Form
	ID      int64
	Options []web.Option
}

func (h *handler) machineList(c *web.Ctx) error {
	f := queryForm(c, "q", "all")
	rows, err := h.svc.Machines(f.Get("q"), f.Get("all") != "")
	if err != nil {
		return err
	}
	return c.Render("machines", "Machines", struct {
		F    *web.Form
		Show []web.Option
		Rows []domain.MachineRow
	}{f, []web.Option{{Value: "all", Label: "Also machines not in use"}}, rows})
}

func (h *handler) machineShow(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	v, err := h.svc.MachineDetail(id)
	if err != nil {
		return err
	}
	return c.Render("machine", v.Machine.Label(), v)
}

func (h *handler) machineNew(c *web.Ctx) error {
	return c.Render("machine_form", "Add machine", simpleForm{F: web.NewForm(map[string]string{"connected": "on"})})
}

func (h *handler) machineEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	m, err := h.svc.Machine(id)
	if err != nil {
		return err
	}
	f := web.NewForm(map[string]string{"code": m.Code, "name": m.Name, "area": m.Area, "connected": web.Checked(m.Connected), "active": web.Checked(m.Active)})
	return c.Render("machine_form", "Edit "+m.Code, simpleForm{F: f, ID: id})
}

func (h *handler) machineSave(c *web.Ctx) error {
	f := c.Form()
	m := domain.Machine{Code: f.Text("code", "Code", 30, true), Name: f.Text("name", "Name", 80, false), Area: f.Text("area", "Area", 60, false), Connected: f.Bool("connected"), Active: f.Bool("active")}
	title := "Add machine"
	if c.R.PathValue("id") != "" {
		id, err := c.PathID()
		if err != nil {
			return err
		}
		old, err := h.svc.Machine(id)
		if err != nil {
			return err
		}
		m.ID, title = id, "Edit "+old.Code
	}
	if f.OK() {
		id, err := h.svc.SaveMachine(c.Actor(), m)
		if err == nil {
			return c.Redirect(path("machines", id), "ok", "Machine saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("machine_form", title, simpleForm{F: f, ID: m.ID})
}

type deviceForm struct {
	F       *web.Form
	ID      int64
	Machine domain.Machine
	Kinds   []web.Option
}

func (h *handler) deviceNew(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	m, err := h.svc.Machine(id)
	if err != nil {
		return err
	}
	return c.Render("device_form", "Add device to "+m.Code, deviceForm{web.NewForm(map[string]string{"kind": domain.Guard, "test_days": "365"}), 0, m, options(domain.Kinds)})
}

func readDevice(f *web.Form) domain.Device {
	return domain.Device{Code: f.Text("code", "Code", 30, true), Name: f.Text("name", "Name", 80, false), Kind: f.Choice("kind", "Kind", options(domain.Kinds), true),
		StopMillis: f.Int("stop_millis", "Permitted stopping time", 0, 600000, false), TestDays: f.Int("test_days", "Test interval", 0, 3650, false),
		ExpectHours: f.Int("expect_hours", "Running hours without a change", 0, 100000, false), SetupAllowed: f.Bool("setup_allowed"), Active: f.Bool("active")}
}

func (h *handler) deviceStore(c *web.Ctx, f *web.Form, d domain.Device, m domain.Machine, title string) error {
	if f.OK() {
		id, err := h.svc.SaveDevice(c.Actor(), d)
		if err == nil {
			return c.Redirect(path("devices", id), "ok", "Device saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("device_form", title, deviceForm{f, d.ID, m, options(domain.Kinds)})
}

func (h *handler) deviceAdd(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	m, err := h.svc.Machine(id)
	if err != nil {
		return err
	}
	f := c.Form()
	d := readDevice(f)
	d.MachineID = id
	return h.deviceStore(c, f, d, m, "Add device to "+m.Code)
}

func (h *handler) device(c *web.Ctx) (domain.DeviceView, error) {
	id, err := c.PathID()
	if err != nil {
		return domain.DeviceView{}, err
	}
	return h.svc.DeviceDetail(id)
}

func (h *handler) deviceShow(c *web.Ctx) error {
	v, err := h.device(c)
	if err != nil {
		return err
	}
	return c.Render("device", v.Machine.Code+" "+v.Device.Label(), v)
}

func (h *handler) deviceEdit(c *web.Ctx) error {
	v, err := h.device(c)
	if err != nil {
		return err
	}
	d := v.Device
	f := web.NewForm(map[string]string{"code": d.Code, "name": d.Name, "kind": d.Kind, "stop_millis": strconv.FormatInt(d.StopMillis, 10), "test_days": strconv.FormatInt(d.TestDays, 10),
		"expect_hours": strconv.FormatInt(d.ExpectHours, 10), "setup_allowed": web.Checked(d.SetupAllowed), "active": web.Checked(d.Active)})
	return c.Render("device_form", "Edit "+d.Code, deviceForm{f, d.ID, v.Machine, options(domain.Kinds)})
}

func (h *handler) deviceSave(c *web.Ctx) error {
	v, err := h.device(c)
	if err != nil {
		return err
	}
	f := c.Form()
	d := readDevice(f)
	d.ID, d.MachineID = v.Device.ID, v.Device.MachineID
	return h.deviceStore(c, f, d, v.Machine, "Edit "+v.Device.Code)
}

func (h *handler) causeList(c *web.Ctx) error {
	list, err := h.svc.Causes(false)
	if err != nil {
		return err
	}
	return c.Render("causes", "Causes", list)
}

// usual is a starting list for shops that have none yet.
var usual = []domain.Cause{
	{Name: "Jam or part stuck", Group: "process"}, {Name: "Loading or unloading", Group: "process"}, {Name: "Tool change or setting", Group: "process"}, {Name: "Cleaning", Group: "process"}, {Name: "Quality check", Group: "process"},
	{Name: "Person in the danger zone", Group: "emergency"}, {Name: "Smoke, noise or other danger", Group: "emergency"},
	{Name: "Switch or sensor out of adjustment", Group: "device"}, {Name: "Dirt, dust or coolant on the device", Group: "device"}, {Name: "Function test", Group: "test"}, {Name: "Touched by mistake", Group: "unwanted"},
}

func (h *handler) causeUsual(c *web.Ctx) error {
	have, err := h.svc.Causes(false)
	if err != nil {
		return err
	}
	if len(have) > 0 {
		return c.Redirect("/causes", "error", "There are causes already. Add the missing ones by hand.")
	}
	for _, x := range usual {
		if _, err := h.svc.SaveCause(c.Actor(), x); err != nil {
			return err
		}
	}
	return c.Redirect("/causes", "ok", "Usual causes added. Rename them so that they fit your machines.")
}

func (h *handler) causeNew(c *web.Ctx) error {
	return c.Render("cause_form", "Add cause", simpleForm{F: web.NewForm(nil), Options: options(domain.Groups)})
}

func (h *handler) causeEdit(c *web.Ctx) error {
	id, err := c.PathID()
	if err != nil {
		return err
	}
	x, err := h.svc.Cause(id)
	if err != nil {
		return err
	}
	return c.Render("cause_form", "Edit cause", simpleForm{web.NewForm(map[string]string{"name": x.Name, "group": x.Group, "active": web.Checked(x.Active)}), id, options(domain.Groups)})
}

func (h *handler) causeSave(c *web.Ctx) error {
	f := c.Form()
	x := domain.Cause{Name: f.Text("name", "Name", 80, true), Group: f.Choice("group", "Group", options(domain.Groups), true), Active: f.Bool("active")}
	title := "Add cause"
	if c.R.PathValue("id") != "" {
		id, err := c.PathID()
		if err != nil {
			return err
		}
		x.ID, title = id, "Edit cause"
	}
	if f.OK() {
		_, err := h.svc.SaveCause(c.Actor(), x)
		if err == nil {
			return c.Redirect("/causes", "ok", "Cause saved.")
		}
		if !f.Absorb(err) {
			return err
		}
	}
	return c.RenderInvalid("cause_form", title, simpleForm{f, x.ID, options(domain.Groups)})
}
