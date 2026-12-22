// Command machine-safety-interlock-log writes down guard openings and safety
// stops and shows what needs attention. It is not a safety function.
package main

import (
	"log"

	"zenvosoft.com/machine-safety-interlock-log/internal/domain"
	"zenvosoft.com/machine-safety-interlock-log/internal/handlers"
	"zenvosoft.com/machine-safety-interlock-log/internal/platform/auth"
	"zenvosoft.com/machine-safety-interlock-log/internal/platform/web"
	"zenvosoft.com/machine-safety-interlock-log/ui"
)

func main() {
	app, err := web.New(web.Config{
		Name:    "Machine Safety Interlock Log",
		Tagline: "Record guard openings and safety stops",
		Accent:  "#b45309",
		Port:    8038,
		RoleNames: map[string]string{
			auth.Viewer:     "Viewer",
			auth.Operator:   "Operator or fitter",
			auth.Supervisor: "Safety officer",
		},
		Nav: []web.NavItem{
			{Label: "Overview", Path: "/dashboard", Role: auth.Viewer},
			{Label: "Machines", Path: "/machines", Role: auth.Viewer},
			{Label: "Safety stops", Path: "/stops", Role: auth.Viewer},
			{Label: "Openings", Path: "/openings", Role: auth.Viewer},
			{Label: "Findings", Path: "/findings", Role: auth.Viewer},
			{Label: "Function tests", Path: "/tests", Role: auth.Viewer},
			{Label: "Bypass permits", Path: "/permits", Role: auth.Viewer},
			{Label: "Reports", Path: "/reports", Role: auth.Viewer},
			{Label: "Import signals", Path: "/import", Role: auth.Supervisor},
			{Label: "Causes", Path: "/causes", Role: auth.Supervisor},
			{Label: "Limits", Path: "/settings", Role: auth.Supervisor},
		},
		Templates: ui.Templates,
		Static:    ui.Static,
	})
	if err != nil {
		log.Fatal(err)
	}
	svc := domain.New(app.DB, app.Audit)
	handlers.Register(app, svc)
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
