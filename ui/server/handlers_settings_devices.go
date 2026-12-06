package server

import (
	"context"
	"errors"
	"net/http"
	"sort"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The Devices section of /settings: one row per gs login, and the two revoke
// paths (one device, or every idle one). Both POSTs answer with the section
// fragment plus its rail entry out of band.
//
// The page does NOT mark a "current device": cookie sessions and CLI device
// tokens are minted on independent paths, so the browser session has no link
// to a device row.

// deviceIdleAfter is how long a device may go unseen before the page calls it
// idle and offers to revoke it.
const deviceIdleAfter = 90 * 24 * time.Hour

// deviceLastActive is when d was last used: its last-seen time, or, for a
// device that never made a request, the time it was added. ok is false only
// when neither timestamp parses.
func deviceLastActive(d devices.Device) (time.Time, bool) {
	if t, ok := parseSettingsTime(d.LastSeenAt); ok {
		return t, true
	}
	return parseSettingsTime(d.CreatedAt)
}

// deviceIdle reports whether d has gone unused for deviceIdleAfter. A device
// with no readable timestamp is never called idle: the bulk revoke must only
// ever act on a device it can show is stale.
func deviceIdle(d devices.Device, now time.Time) bool {
	t, ok := deviceLastActive(d)
	return ok && now.Sub(t) >= deviceIdleAfter
}

// deviceTone is the recency dot: green within the hour, blue within 30 days,
// gray up to 90, amber once idle.
func deviceTone(last, now time.Time) views.SettingsTone {
	switch d := now.Sub(last); {
	case d <= time.Hour:
		return views.ToneGreen
	case d <= 30*24*time.Hour:
		return views.ToneBlue
	case d < deviceIdleAfter:
		return views.ToneGray
	default:
		return views.ToneAmber
	}
}

// settingsDevicesData builds the Devices section for user, most recently
// active device first.
func (s *Server) settingsDevicesData(ctx context.Context, user *users.User, now time.Time) views.SettingsDevicesData {
	devs := s.opts.Devices.ByUser(ctx, user.ULID)
	sort.SliceStable(devs, func(i, j int) bool {
		ti, _ := deviceLastActive(devs[i])
		tj, _ := deviceLastActive(devs[j])
		return ti.After(tj)
	})
	var d views.SettingsDevicesData
	for _, dev := range devs {
		row := views.SettingsDeviceRow{ULID: dev.ULID, Name: dev.Name, IP: dev.LastSeenIP, Tone: views.ToneGray, Agent: dev.Agent}
		if t, ok := parseSettingsTime(dev.LastSeenAt); ok {
			row.Seen = true
			row.LastSeen = settingsAgo(t, now)
		}
		if t, ok := parseSettingsTime(dev.CreatedAt); ok {
			row.Added = settingsDate(t, now)
		}
		if t, ok := deviceLastActive(dev); ok {
			row.Tone = deviceTone(t, now)
			row.IdleDays = int(now.Sub(t) / (24 * time.Hour))
		}
		d.Rows = append(d.Rows, row)
		if deviceIdle(dev, now) {
			d.Idle = append(d.Idle, row)
		}
	}
	d.Rail = devicesRailItem(d)
	return d
}

// handleSettingsDeviceRevoke serves POST /settings/devices/{id}/revoke, the
// confirm step's button. Only the viewer's own devices can be revoked here; a
// device that is gone already, or is someone else's, just re-renders the
// section (the row disappears, or never existed as far as this viewer can
// tell).
func (s *Server) handleSettingsDeviceRevoke(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.currentUser(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	id := chi.URLParam(r, "id")
	failed := ""
	if dev, found := s.opts.Devices.ByULID(r.Context(), id); found && dev.UserULID == user.ULID {
		if err := s.opts.Devices.Delete(r.Context(), id); err != nil && !errors.Is(err, devices.ErrNotFound) {
			log.ErrorContext(r.Context(), "ui settings revoke device", "device", id, "err", err)
			failed = id
		}
	}
	now := time.Now()
	d := s.settingsDevicesData(r.Context(), user, now)
	d.RevokeFailed = failed
	s.renderSettingsDevices(w, r, d)
}

// handleSettingsDevicesRevokeIdle serves POST /settings/devices/revoke-idle,
// the idle notice's bulk revoke. The form names the devices it showed; each
// is revoked only if it is still the viewer's and STILL idle now, so a
// machine that came back between render and click survives, and nothing the
// viewer was not shown is ever touched.
func (s *Server) handleSettingsDevicesRevokeIdle(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.currentUser(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	now := time.Now()
	failed := false
	if err := r.ParseForm(); err != nil {
		failed = true
	} else {
		for _, id := range r.Form["ulid"] {
			dev, found := s.opts.Devices.ByULID(r.Context(), id)
			if !found || dev.UserULID != user.ULID || !deviceIdle(dev, now) {
				continue
			}
			if err := s.opts.Devices.Delete(r.Context(), id); err != nil && !errors.Is(err, devices.ErrNotFound) {
				log.ErrorContext(r.Context(), "ui settings revoke idle device", "device", id, "err", err)
				failed = true
			}
		}
	}
	d := s.settingsDevicesData(r.Context(), user, now)
	d.IdleRevokeFailed = failed && len(d.Idle) > 0
	s.renderSettingsDevices(w, r, d)
}

// renderSettingsDevices answers a devices POST: the section fragment for
// htmx, a redirect back to the section otherwise.
func (s *Server) renderSettingsDevices(w http.ResponseWriter, r *http.Request, d views.SettingsDevicesData) {
	if !isHTMX(r) {
		http.Redirect(w, r, "/settings#devices", http.StatusSeeOther)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.SettingsDevicesFragment(d).Render(r.Context(), w)
}
