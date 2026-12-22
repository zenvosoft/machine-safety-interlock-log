# Machine Safety Interlock Log

Records when guards open, light curtains are interrupted and emergency stops are pressed. It measures how long the machine took to stand still, asks for the cause, and points out what looks dangerous: a machine that did not stop, one that ran with an open door, or an interlock that nobody has opened for suspiciously long.

**This is a log, not a safety function.** The safety controller of the machine protects people. Do not use this program to stop a machine, to permit a start, or to decide that a machine is safe.

**Status:** compiled with Go 1.27.5 and checked on Windows on 22 December 2026 by an automated run through its pages, forms and API with test data, plus unit tests. No safety controller, PLC or gateway was connected in these tests: the signals came from a file and from API calls. It has not been used in production.

## Features

- **Machines with their protective devices**: guard doors, guard locking, emergency stops, light curtains, scanners, two-hand controls and mats.
- **Signals through a JSON API or a CSV file**, with milliseconds. A message can be sent twice without harm.
- **Safety stops** with stopping time, time until the restart, cause, comment and near miss. Stops of machines without a connection are written down by hand.
- **Findings by rules**, listed below, and findings reported by people, such as a spare actuator in a switch. Each one gets a person, an action and a date.
- **Second person**: whoever finished an action cannot confirm it. A critical finding of a device also needs a passed function test after the repair.
- **Function tests** with interval, four points to look at and a measured time.
- **Bypass permits** with reason, protection meanwhile, time limit and approval by another person. After the end a function test is due.
- **Reports**: stops for 100 running hours, stopping times by device, causes, hours of the day, CSV exports.

## What makes a finding

| Finding | Severity | Rule |
|---|---|---|
| Machine did not stop | Critical | no standstill within 10 seconds after a device asked for a stop; the limit can be changed |
| Stopped too slowly | Critical | stopping time > permitted time of the device |
| Ran with an open guard | Critical | the machine starts, or leaves setup mode, while a device is open that must be closed |
| Function test failed | Critical | a point is not fulfilled or the measured time is too long |
| Near miss or injury | Critical | entered with the cause of a stop |
| Device reports a fault | Major | the controller sends `fault` |
| Never opens | Major | no change during the running hours set for the device |
| Bypass not ended in time | Major | the time of the permit is over |
| Contact flickers | Minor | 5 openings shorter than one second within one hour |

The same finding is not listed twice while it is open; its count goes up. If a standstill signal arrives late but its time was within the limit, the finding is dismissed with this reason.

## How numbers are made

- Safety stop = a device opens while the machine runs, without a bypass permit, and not in a permitted setup mode. Devices that open before the standstill belong to the same stop.
- Stopping time = time of `stopped` − time of `open`. It contains the delays of controller and gateway. It shows a trend and does not replace a measurement for the safety distance.
- Stops for 100 running hours = safety stops ÷ running time × 100.
- Next function test = last passed test + interval. Without a test, the interval counts from the day the device was added.

## Settings that you must decide

The numbers in the program are starting values, not legal limits. Take the permitted stopping time from the calculation of the safety distance (ISO 13855), the test interval from the manual of the device and machine and from ISO 14119 or the standard that applies to you, and the rules for bypassing from your national law and your risk assessment. Ask your safety expert. The program does not check any of this and does not make a machine conform to a standard.

<!-- included -->
## Included in the application

- Setup page that creates the first administrator with a one-time code from the console
- Users with four roles, password change and an administrator page to manage them
- API tokens with their own role, which can be revoked at any time
- Audit trail of changes, with who, when and what
- Download of a backup of all records from the browser
- Pages that adapt to phones, tablets and wide screens, and a print layout
- One program file with all pages inside: no database server, no Node.js, no Docker, no third-party packages
<!-- /included -->

## Run

Needs Go 1.24 or later and nothing else.

    go run .

Open http://127.0.0.1:8038 and enter the setup code printed in the terminal. Then add the causes, the machines with their devices, and at least two users with the role Safety officer.

| Variable | Default | Meaning |
|---|---|---|
| `ADDR` | `127.0.0.1:8038` | listen address |
| `DATA_DIR` | `data` | data folder; one running copy per folder |
| `TLS_CERT`, `TLS_KEY` | – | serve HTTPS |
| `COOKIE_SECURE` | – | set to `true` behind an HTTPS proxy |

Run the unit tests with `go test ./...`

<!-- pages -->
## Pages

| Page | Address | Lowest role |
|---|---|---|
| Overview | `/dashboard` | Viewer |
| Machines | `/machines` | Viewer |
| Safety stops | `/stops` | Viewer |
| Openings | `/openings` | Viewer |
| Findings | `/findings` | Viewer |
| Function tests | `/tests` | Viewer |
| Bypass permits | `/permits` | Viewer |
| Reports | `/reports` | Viewer |
| Import signals | `/import` | Safety officer |
| Causes | `/causes` | Safety officer |
| Limits | `/settings` | Safety officer |
| Users | `/admin/users` | Administrator |
| API tokens | `/admin/tokens` | Administrator |
| Audit trail | `/admin/audit` | Administrator |
| Download backup | `/admin/backup` | Administrator |
| Public start page | `/` | none |
| Health check | `/healthz` | none |
<!-- /pages -->

## Roles

| Role | Can do |
|---|---|
| Viewer | see everything, export |
| Operator or fitter | explain stops, report findings, finish actions, record tests, ask for a bypass and end it |
| Safety officer | also machines, devices, causes, limits, imports, reviews, assigning and closing findings, bypass permits |
| Administrator | also users, API tokens, audit trail and backup |

## API

Create a token on the page API tokens. A gateway needs the role Operator or fitter.

    curl -X POST http://127.0.0.1:8038/api/v1/signals \
      -H "Authorization: Bearer YOUR_TOKEN" -H "Content-Type: application/json" \
      -d '{"signals":[
        {"at":"2026-05-31T14:07:01.120+02:00","machine":"PRESS-1","device":"DOOR-L","state":"open"},
        {"at":"2026-05-31T14:07:01.410+02:00","machine":"PRESS-1","state":"stopped"}]}'

States of a device are `open`, `closed` and `fault`. States of a machine are `running`, with `mode` `auto` or `setup`, `stopped`, and `alive` as a sign of life. Take the time in the controller or gateway, not on arrival. Without `at` the time of arrival counts.

The answer says how many signals changed something, were known already, came too late or were unknown. Signals older than the last one of the machine are left out, so send them in order. At most 20,000 signals fit in one message. Read the signals from outputs that the safety controller offers for diagnosis, and never wire this program into the safety circuit.

<!-- endpoints -->
### All API endpoints

| Method | Address | Lowest role |
|---|---|---|
| POST | `/api/v1/signals` | Operator or fitter |
| GET | `/api/v1/machines` | Viewer |
| GET | `/api/v1/findings` | Viewer |
<!-- /endpoints -->

## Limits

- No fieldbus or PLC protocol is built in, and no gateway is included. You need a program that reads the controller and calls the API, or a log file.
- It does not alert by e-mail, SMS or horn. Somebody must look at the overview.
- A bypass permit is a record. The program cannot see whether a device is really bypassed.
- A device that is defeated keeps sending "closed". The rule for devices that never open gives a hint, not a proof.
- Test points are the same for all kinds of devices. A detailed checklist of the maker stays on paper or in your maintenance system.
- Records are not signed electronically, and the program is not certified for any purpose.

<!-- zenvosoft -->
## Data and security

- Data is stored in the data folder. Every change is written to disk before it is confirmed, and replayed after a crash.
- Passwords are stored as salted PBKDF2-SHA256 hashes with 600,000 rounds. API tokens are stored as hashes only.
- Sign-in is blocked for a few minutes after repeated wrong passwords, and sessions end after 12 hours.
- Forms are protected against cross-site requests, and pages are sent with a content security policy.
- The server listens on this computer only until you change `ADDR`. Turn on HTTPS before you use it over a network.
- To restore the records, save the backup as `snapshot.json` in an empty data folder and start the application. Files that the application keeps outside its records, where it has any, must be copied separately.

## Project layout

    main.go                 settings and start
    internal/domain/        records, business rules and calculations
    internal/handlers/      pages, forms, CSV exports and JSON API
    internal/platform/      storage, sign-in, audit trail and web server
    ui/templates/           HTML pages
    ui/static/              styles

Build one program file with `go build -trimpath -o bin/ .`

## About Zenvosoft

[Zenvosoft](https://www.zenvosoft.com) provides engineering and technology services for small and medium
businesses, with 20+ years of experience in software, automation and IT projects. We start with the work
your team does today, agree on a measurable result, and hand over code and documentation your team can maintain.

**What we do**

- [AI engineering](https://www.zenvosoft.com/services/ai-solutions)
- [Factory automation](https://www.zenvosoft.com/services/factory-automation)
- [Custom software](https://www.zenvosoft.com/services/custom-software-development)
- [Business automation](https://www.zenvosoft.com/services/business-process-automation)
- [Cloud and DevOps](https://www.zenvosoft.com/services/cloud-devops)
- [Data and analytics](https://www.zenvosoft.com/services/data-engineering-analytics)
- [Managed IT and security](https://www.zenvosoft.com/services/managed-it-cybersecurity)
- [Digital platforms](https://www.zenvosoft.com/services/commerce-digital-platforms)
- [SEO, technical SEO and AEO](https://www.zenvosoft.com/services/seo-technical-seo-aeo)

## Contact

Do you want this application adapted to your site, connected to your machines or ERP, or installed for you?

- Contact page: https://www.zenvosoft.com/contact
- Email: [hello@zenvosoft.com](mailto:hello@zenvosoft.com)
- Website: https://www.zenvosoft.com

## Contributors

Designed, written and maintained by **Zenvosoft**.

Copyright 2026 Zenvosoft.
<!-- /zenvosoft -->
