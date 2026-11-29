package main

import (
	_ "embed"
	"fmt"
	"html/template"
	"io"
	"time"

	"netgear-plus-unifi/internal/device"
	"netgear-plus-unifi/internal/poller"
	"netgear-plus-unifi/internal/provision"
	"netgear-plus-unifi/internal/telemetry"
)

// statusPageRefresh is how often the browser reloads the page.
const statusPageRefresh = 10 * time.Second

//go:embed statuspage.html
var statusPageHTML string

var statusPageTemplate = template.Must(template.New("status").Parse(statusPageHTML))

// tone is a badge's colour class in the page's stylesheet.
type tone string

const (
	toneOK    tone = "ok"
	toneWarn  tone = "warn"
	toneBad   tone = "bad"
	toneMuted tone = "muted"
)

type badge struct {
	Label  string
	Tone   tone
	Detail string
}

type statusPage struct {
	Generated      string
	RefreshSeconds int
	Switches       []switchView
}

type switchView struct {
	ID           string
	Model        string
	Firmware     string
	ManagementIP string
	UniFiModel   string
	UniFiMAC     string
	UniFi        badge
	Polling      badge
	Sync         badge
	PollError    string
	SyncError    string
	SyncPlan     []string
	SyncWarnings []string
	DesiredCfg   string
	ProcessedCfg string
	Ports        []portView
}

type portView struct {
	Index int
	Name  string
	Link  badge
	Speed string
	RX    string
	TX    string
	CRC   string
	// CRCBad marks a port with CRC errors (cabling or duplex problems).
	CRCBad bool
}

func renderStatusPage(w io.Writer, switches []switchStatus, now time.Time) error {
	page := statusPage{
		Generated:      now.Format("15:04:05"),
		RefreshSeconds: int(statusPageRefresh / time.Second),
	}
	for _, s := range switches {
		page.Switches = append(page.Switches, newSwitchView(s))
	}
	return statusPageTemplate.Execute(w, page)
}

func newSwitchView(s switchStatus) switchView {
	v := switchView{
		ID:           s.ID,
		UniFiModel:   s.Device.Model,
		UniFiMAC:     s.Device.MAC,
		UniFi:        unifiBadge(s.Device),
		Polling:      pollingBadge(s.Source),
		Sync:         syncBadge(s.ConfigSync),
		PollError:    s.Source.LastError,
		SyncError:    s.ConfigSync.LastError,
		SyncPlan:     s.ConfigSync.LastPlan,
		SyncWarnings: s.ConfigSync.Warnings,
		DesiredCfg:   s.ConfigSync.DesiredCfgVersion,
		ProcessedCfg: s.ConfigSync.ProcessedCfgVersion,
	}
	if snap := s.Source.Snapshot; snap != nil {
		v.Model = snap.Device.Model
		v.Firmware = snap.Device.Firmware
		v.ManagementIP = snap.Device.ManagementIP
		for _, p := range snap.Ports {
			v.Ports = append(v.Ports, newPortView(p))
		}
	}
	return v
}

func unifiBadge(d device.Status) badge {
	switch {
	case d.Paused:
		return badge{Label: "paused", Tone: toneBad, Detail: d.PauseReason}
	case d.Phase == device.PhaseConnected:
		return badge{Label: "connected", Tone: toneOK}
	case d.Phase == device.PhaseAdopting:
		return badge{Label: "adopting", Tone: toneWarn}
	default:
		return badge{Label: "pending adoption", Tone: toneWarn}
	}
}

func pollingBadge(s poller.Status) badge {
	var age string
	if s.AgeSeconds != nil {
		age = fmt.Sprintf("data %.0f s old", *s.AgeSeconds)
	}
	switch s.State {
	case poller.StateOK:
		return badge{Label: "ok", Tone: toneOK, Detail: age}
	case poller.StateStarting:
		return badge{Label: "starting", Tone: toneMuted}
	default:
		detail := fmt.Sprintf("%d failed polls", s.ConsecutiveFailures)
		if age != "" {
			detail += ", " + age
		}
		return badge{Label: "unavailable", Tone: toneBad, Detail: detail}
	}
}

func syncBadge(s provision.Status) badge {
	switch s.State {
	case provision.StateInSync:
		return badge{Label: "in sync", Tone: toneOK}
	case provision.StatePending:
		return badge{Label: "pending", Tone: toneWarn}
	case provision.StateDryRun:
		return badge{Label: "dry run", Tone: toneWarn, Detail: "planned, nothing written"}
	case provision.StateFailed:
		return badge{Label: "failed", Tone: toneBad}
	case provision.StateWaiting:
		return badge{Label: "waiting", Tone: toneMuted, Detail: "no configuration from UniFi yet"}
	case provision.StateDisabled:
		return badge{Label: "writes off", Tone: toneMuted}
	case provision.StateUnsupported:
		return badge{Label: "read-only model", Tone: toneMuted}
	default:
		return badge{Label: string(s.State), Tone: toneMuted}
	}
}

func newPortView(p telemetry.Port) portView {
	v := portView{
		Index: p.Index,
		Name:  p.Name,
		Speed: "–",
		RX:    formatRate(p.RXBytesPerS),
		TX:    formatRate(p.TXBytesPerS),
		CRC:   "–",
	}
	switch {
	case p.LinkUp:
		v.Link = badge{Label: "up", Tone: toneOK}
		v.Speed = formatSpeed(p.SpeedMbps, p.FullDuplex)
	case p.Enabled != nil && !*p.Enabled:
		v.Link = badge{Label: "disabled", Tone: toneMuted}
	default:
		v.Link = badge{Label: "down", Tone: toneMuted}
	}
	if p.CRCErrors != nil {
		v.CRC = fmt.Sprint(*p.CRCErrors)
		v.CRCBad = *p.CRCErrors > 0
	}
	return v
}

func formatSpeed(mbps *int, fullDuplex *bool) string {
	if mbps == nil || *mbps == 0 {
		return "–"
	}
	s := fmt.Sprintf("%d Mbit/s", *mbps)
	if *mbps >= 1000 && *mbps%1000 == 0 {
		s = fmt.Sprintf("%d Gbit/s", *mbps/1000)
	}
	if fullDuplex != nil && !*fullDuplex {
		s += " half"
	}
	return s
}

// formatRate shows a byte rate in bits per second, as link speeds are.
func formatRate(bytesPerS *float64) string {
	if bytesPerS == nil {
		return "–"
	}
	bits := *bytesPerS * 8
	switch {
	case bits >= 1e9:
		return fmt.Sprintf("%.1f Gbit/s", bits/1e9)
	case bits >= 1e6:
		return fmt.Sprintf("%.1f Mbit/s", bits/1e6)
	case bits >= 1e3:
		return fmt.Sprintf("%.1f kbit/s", bits/1e3)
	default:
		return fmt.Sprintf("%.0f bit/s", bits)
	}
}
