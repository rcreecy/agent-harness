package activation

import (
	"html/template"
	"io"
)

// RenderApprovalPanel produces a passive document for an operator. It owns no
// network endpoint, action controls, request payloads, or client credentials.
func RenderApprovalPanel(out io.Writer, inbox ApprovalInbox) error {
	return approvalPanel.Execute(out, inbox)
}

var approvalPanel = template.Must(template.New("approval-panel").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; form-action 'none'"><title>Agent Harness approvals</title>
<style>body{font:16px/1.5 system-ui,sans-serif;max-width:900px;margin:40px auto;padding:0 24px;color:#172133;background:#f7f9fc}h1{font-size:28px}article,section{background:white;border:1px solid #cbd5e1;border-radius:8px;padding:18px;margin:14px 0}dt{font-weight:600}dd{margin:0 0 9px;overflow-wrap:anywhere}small{color:#475569}summary{cursor:pointer}code{overflow-wrap:anywhere}</style></head>
<body><h1>Native approvals</h1><p>Read-only observation. {{.Action}}</p><p>Observation state: <strong>{{.ObservationState}}</strong></p>
{{if .Truncated}}<p role="status">The inventory is truncated. Additional waits may exist.</p>{{end}}
{{range .Waits}}<article><h2>{{if .Profile.Name}}{{.Profile.Name}}{{else}}{{.Role}}{{end}} <small>{{.Role}}</small></h2><p><strong>{{.Status}}</strong> · {{.Category}}</p><dl><dt>Execution slot</dt><dd>{{.ExecutionSlot}}</dd><dt>Last observation</dt><dd>{{if .ObservedAt}}{{.ObservedAt}}{{else}}Unknown{{end}}</dd><dt>Waiting duration</dt><dd>{{.WaitingDuration}}</dd></dl><details><summary>Worker and task reference</summary><dl><dt>Task</dt><dd><code>{{.TaskID}}</code></dd><dt>Workstream</dt><dd><code>{{.WorkstreamID}}</code></dd><dt>Reservation</dt><dd><code>{{.ReservationID}}</code></dd><dt>Native thread</dt><dd><code>{{.NativeSessionID}}</code></dd><dt>Turn</dt><dd><code>{{.TurnID}}</code></dd></dl></details></article>{{else}}<section>{{if eq .ObservationState "STATUS_ONLY"}}No approval or unconfirmed worker wait was returned by the bounded inventory.{{else}}Current native waits are unavailable while observation is fenced.{{end}}</section>{{end}}
<section><h2>Qualification audit</h2><p>Isolated fixture observations only. A resolved request does not establish a human decision or a successful native action.</p>{{range .FixtureHistory.Entries}}<p>{{.ObservedAt}} · {{.Category}} · {{.State}} · {{.EvidenceClass}} <small>{{.RequestKey}}</small></p>{{else}}<p>No fixture observations in this mission.</p>{{end}}{{if .FixtureHistory.Truncated}}<p>Audit history truncated.</p>{{end}}</section>
<details><summary>Mission binding</summary><dl><dt>Project</dt><dd>{{.ProjectID}}</dd><dt>Mission</dt><dd>{{.MissionID}}</dd><dt>Grant version</dt><dd>{{.GrantVersion}}</dd></dl></details></body></html>`))
