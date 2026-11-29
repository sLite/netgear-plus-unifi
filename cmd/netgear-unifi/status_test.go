package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"netgear-plus-unifi/internal/device"
	"netgear-plus-unifi/internal/poller"
	"netgear-plus-unifi/internal/provision"
	"netgear-plus-unifi/internal/telemetry"
)

func ptr[T any](v T) *T { return &v }

func healthySwitch() switchStatus {
	return switchStatus{
		ID:     "gs308ev4",
		Device: device.Status{SwitchID: "gs308ev4", MAC: "28:94:01:00:00:01", Model: "USL8LP", Phase: device.PhaseConnected},
		Source: poller.Status{
			State:      poller.StateOK,
			AgeSeconds: ptr(4.2),
			Snapshot: &telemetry.Snapshot{
				Device: telemetry.Device{Model: "GS308Ev4", Firmware: "V1.0.1.9", ManagementIP: "192.168.1.6"},
				Ports: []telemetry.Port{
					{
						PortReading: telemetry.PortReading{Index: 1, Name: "NAS <uplink>", LinkUp: true, SpeedMbps: ptr(1000), FullDuplex: ptr(true), CRCErrors: ptr(uint64(0))},
						RXBytesPerS: ptr(125_000.0), TXBytesPerS: ptr(12.5),
					},
					{
						PortReading: telemetry.PortReading{Index: 2, LinkUp: true, SpeedMbps: ptr(100), FullDuplex: ptr(false), CRCErrors: ptr(uint64(3))},
					},
					{PortReading: telemetry.PortReading{Index: 3, Enabled: ptr(false)}},
					{PortReading: telemetry.PortReading{Index: 4, Enabled: ptr(true)}},
				},
			},
		},
		ConfigSync: provision.Status{Enabled: true, State: provision.StateInSync, DesiredCfgVersion: "abc", ProcessedCfgVersion: "abc"},
	}
}

func renderPage(t *testing.T, switches ...switchStatus) string {
	t.Helper()
	var b strings.Builder
	if err := renderStatusPage(&b, switches, time.Date(2026, 11, 29, 12, 34, 56, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestStatusPageHealthySwitch(t *testing.T) {
	page := renderPage(t, healthySwitch())
	for _, want := range []string{
		"updated 12:34:56",
		`<meta http-equiv="refresh" content="10">`,
		"GS308Ev4", "V1.0.1.9", `href="http://192.168.1.6/"`,
		`<span class="badge ok">connected</span>`,
		`<span class="badge ok">ok</span><div class="detail">data 4 s old</div>`,
		`<span class="badge ok">in sync</span>`,
		"NAS &lt;uplink&gt;", // names are escaped
		"1 Gbit/s", "1.0 Mbit/s", "100 bit/s",
		"100 Mbit/s half",
		`<span class="badge bad">3</span>`,
		`<span class="badge muted">disabled</span>`,
		`<span class="badge muted">down</span>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(page, "not processed yet") {
		t.Error("processed cfgversion shown as pending")
	}
}

func TestStatusPageProblems(t *testing.T) {
	s := healthySwitch()
	s.Device.Paused, s.Device.PauseReason = true, "controller rejected inform"
	s.Source = poller.Status{State: poller.StateUnavailable, ConsecutiveFailures: 3, LastError: "login: wrong password"}
	s.ConfigSync = provision.Status{
		Enabled: true, State: provision.StateFailed, DesiredCfgVersion: "new", ProcessedCfgVersion: "old",
		LastPlan: []string{"vlan 20: add port 3"}, Warnings: []string{"port 9 does not exist"}, LastError: "read-back mismatch",
	}
	page := renderPage(t, s)
	for _, want := range []string{
		`<span class="badge bad">paused</span><div class="detail">controller rejected inform</div>`,
		`<span class="badge bad">unavailable</span><div class="detail">3 failed polls</div>`,
		`<span class="badge bad">failed</span>`,
		"Polling: login: wrong password",
		"Sync: read-back mismatch",
		"<code>new</code>, not processed yet",
		"vlan 20: add port 3", "port 9 does not exist",
		"No port data yet.",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

func TestSyncBadgeLabels(t *testing.T) {
	for state, want := range map[provision.State]badge{
		provision.StateDisabled:    {Label: "writes off", Tone: toneMuted},
		provision.StateWaiting:     {Label: "waiting", Tone: toneMuted, Detail: "no configuration from UniFi yet"},
		provision.StatePending:     {Label: "pending", Tone: toneWarn},
		provision.StateInSync:      {Label: "in sync", Tone: toneOK},
		provision.StateDryRun:      {Label: "dry run", Tone: toneWarn, Detail: "planned, nothing written"},
		provision.StateFailed:      {Label: "failed", Tone: toneBad},
		provision.StateUnsupported: {Label: "read-only model", Tone: toneMuted},
		"something_new":            {Label: "something_new", Tone: toneMuted},
	} {
		if got := syncBadge(provision.Status{State: state}); got != want {
			t.Errorf("syncBadge(%q) = %+v, want %+v", state, got, want)
		}
	}
}

func TestStatusServerRoutes(t *testing.T) {
	srv := httptest.NewServer(statusServer("", func() []switchStatus { return []switchStatus{healthySwitch()} }).Handler)
	defer srv.Close()

	get := func(path string) (*http.Response, string) {
		t.Helper()
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp, string(body)
	}

	resp, body := get("/")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") || !strings.Contains(body, "gs308ev4") {
		t.Errorf("GET /: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	resp, body = get("/status")
	var decoded struct {
		Switches []switchStatus `json:"switches"`
	}
	if err := json.Unmarshal([]byte(body), &decoded); err != nil || resp.StatusCode != http.StatusOK || len(decoded.Switches) != 1 {
		t.Errorf("GET /status: %d %v %q", resp.StatusCode, err, body)
	}

	if resp, body = get("/healthz"); resp.StatusCode != http.StatusOK || body != "ok\n" {
		t.Errorf("GET /healthz: %d %q", resp.StatusCode, body)
	}
	if resp, _ = get("/other"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("GET /other: %d, want 404", resp.StatusCode)
	}
}
