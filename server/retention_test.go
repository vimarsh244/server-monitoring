package main

import (
	"context"
	"database/sql"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func TestEffectiveRetentionDays(t *testing.T) {
	settings := Settings{RetentionDays: 30}
	seven := 7
	forever := retentionForever
	cases := []struct {
		name string
		dev  Device
		want int
	}{
		{"inherit", Device{}, 30},
		{"finite-override", Device{RetentionOverride: &seven}, 7},
		{"forever-override", Device{RetentionOverride: &forever}, 0},
	}
	for _, c := range cases {
		if got := effectiveRetentionDays(c.dev, settings); got != c.want {
			t.Errorf("%s: effectiveRetentionDays = %d, want %d", c.name, got, c.want)
		}
	}
	settings.RetentionDays = retentionForever
	if got := effectiveRetentionDays(Device{}, settings); got != retentionForever {
		t.Errorf("inherit with global forever = %d, want 0", got)
	}
	if got := effectiveRetentionDays(Device{RetentionOverride: &seven}, settings); got != 7 {
		t.Errorf("finite override with global forever = %d, want 7", got)
	}
}

func TestForeverRangesAndCustomWindowUnits(t *testing.T) {
	if got, want := rangeKeys(availableRanges(retentionForever)), "15m,1h,6h,24h,7d,30d,90d,180d,365d"; got != want {
		t.Fatalf("availableRanges(forever) = %s, want %s", got, want)
	}
	now := int64(1_800_000_000)
	label, since, until, ok := resolveRange("365d", retentionForever, now)
	if !ok || label != "365d" || since != now-365*daySeconds || until != now {
		t.Fatalf("365d with forever should not clamp: %q %d %d %v", label, since, until, ok)
	}
	label, since, _, ok = resolveRange("90d", 7, now)
	if !ok || label != "7d" || since != now-7*daySeconds {
		t.Fatalf("90d with 7d device retention should clamp: %q %d %v", label, since, ok)
	}
	if _, _, _, ok := resolveRange("366d", retentionForever, now); ok {
		t.Fatal("366d should still be rejected; supported presets stop at 365d")
	}

	from, to, ok := resolveCustomRange(10, now+500, retentionForever, now)
	if !ok || from != 10 || to != now {
		t.Fatalf("forever custom window should only clamp future end: %d %d %v", from, to, ok)
	}
	from, to, ok = resolveCustomRange(now-1000*daySeconds, now-60, retentionForever, now)
	if !ok || from != now-1000*daySeconds || to != now-60 {
		t.Fatalf("forever custom window should keep old history: %d %d %v", from, to, ok)
	}
	from, to, ok = resolveCustomRange(-50, now, retentionForever, now)
	if !ok || from != 0 || to != now {
		t.Fatalf("forever custom window should clamp negative start to epoch: %d %d %v", from, to, ok)
	}
	for _, c := range [][2]int64{{now, now}, {now + 10, now + 20}, {now - 10, now - 20}} {
		if _, _, ok := resolveCustomRange(c[0], c[1], retentionForever, now); ok {
			t.Errorf("forever custom window %v should be rejected", c)
		}
	}

	from, to, ok = resolveCustomRange(10, now+500, 7, now)
	if !ok || from != now-7*daySeconds || to != now {
		t.Fatalf("finite custom window should clamp to [now-7d, now]: %d %d %v", from, to, ok)
	}
}

func TestGlobalForeverSettingAndRangesAPI(t *testing.T) {
	_, ts, client, clock := newTestEnv(t)
	base := ts.URL
	status, body := login(t, client, base, "correct-horse-battery")
	mustStatus(t, status, http.StatusOK, body)
	enr := enrollAgent(t, client, base, "forever-vm")

	// Global Forever disables retention and still bumps config_version.
	status, body, _ = doReq(t, client, http.MethodPatch, base+"/api/settings", map[string]any{"retention_days": 0}, "")
	mustStatus(t, status, http.StatusOK, body)
	settings := decode[Settings](t, body)
	if settings.RetentionDays != retentionForever || settings.ConfigVersion != 2 {
		t.Fatalf("unexpected forever settings: %+v", settings)
	}
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/settings", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	if got := decode[Settings](t, body); got.RetentionDays != retentionForever {
		t.Fatalf("GET settings did not persist Forever: %+v", got)
	}

	// Existing devices without an override inherit global Forever.
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/overview", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	ov := decode[overviewResponse](t, body)
	if ov.Settings.RetentionDays != retentionForever || len(ov.Devices) != 1 {
		t.Fatalf("unexpected overview settings/devices: %+v", ov)
	}
	dev := ov.Devices[0]
	if dev.RetentionDays != retentionForever || dev.RetentionOverride != nil {
		t.Fatalf("unexpected inherited device retention: %+v", dev)
	}

	now := clock.Unix()
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+enr.DeviceID+"?range=365d", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	detail := decode[deviceResponse](t, body)
	if detail.Series.Range != "365d" || detail.Series.Since != now-365*daySeconds || detail.Series.Until != now {
		t.Fatalf("forever should not clamp 365d: %+v", detail.Series)
	}
	if got, want := rangeKeys(detail.Ranges), "15m,1h,6h,24h,7d,30d,90d,180d,365d"; got != want {
		t.Fatalf("forever ranges = %s, want %s", got, want)
	}

	// Forever custom windows clamp only to [0, now].
	future := now + 3600
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+enr.DeviceID+"?from=10&to="+itoa(future), nil, "")
	mustStatus(t, status, http.StatusOK, body)
	detail = decode[deviceResponse](t, body)
	if detail.Series.Range != "custom" || detail.Series.Since != 10 || detail.Series.Until != now {
		t.Fatalf("forever custom window mismatch: %+v", detail.Series)
	}
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+enr.DeviceID+"?from=-50&to="+itoa(future), nil, "")
	mustStatus(t, status, http.StatusOK, body)
	detail = decode[deviceResponse](t, body)
	if detail.Series.Since != 0 || detail.Series.Until != now {
		t.Fatalf("forever custom negative start should clamp to epoch: %+v", detail.Series)
	}
	for _, qs := range []string{
		"from=" + itoa(now) + "&to=" + itoa(now),
		"from=" + itoa(now+10) + "&to=" + itoa(now+20),
	} {
		status, body, _ = doReq(t, client, http.MethodGet, base+"/api/devices/"+enr.DeviceID+"?"+qs, nil, "")
		mustStatus(t, status, http.StatusBadRequest, body)
	}

	// Validation rejects negative, too large, fractional and non-numeric values.
	for _, payload := range []map[string]any{
		{"retention_days": -1},
		{"retention_days": 366},
		{"retention_days": 1.5},
		{"retention_days": "forever"},
		{"retention_days": true},
		{"retention_days": nil},
	} {
		status, body, _ = doReq(t, client, http.MethodPatch, base+"/api/settings", payload, "")
		mustStatus(t, status, http.StatusBadRequest, body)
	}
	status, body, _ = doReq(t, client, http.MethodGet, base+"/api/settings", nil, "")
	mustStatus(t, status, http.StatusOK, body)
	if got := decode[Settings](t, body); got.RetentionDays != retentionForever || got.ConfigVersion != 2 {
		t.Fatalf("invalid settings PATCH changed state: %+v", got)
	}
}

func TestPerDeviceRetentionOverrideAPI(t *testing.T) {
	_, ts, client, clock := newTestEnv(t)
	base := ts.URL
	status, body := login(t, client, base, "correct-horse-battery")
	mustStatus(t, status, http.StatusOK, body)

	createdA := createDevice(t, client, base, "alpha")
	if createdA.Device.RetentionDays != 30 || createdA.Device.RetentionOverride != nil {
		t.Fatalf("new device should inherit global retention: %+v", createdA.Device)
	}
	a := enrollWithKey(t, client, base, createdA.InstallKey, "alpha")
	b := enrollAgent(t, client, base, "bravo")
	c := enrollAgent(t, client, base, "charlie")
	now := clock.Unix()

	patchDevice := func(id string, payload map[string]any) DeviceView {
		t.Helper()
		status, body, _ := doReq(t, client, http.MethodPatch, base+"/api/devices/"+id, payload, "")
		mustStatus(t, status, http.StatusOK, body)
		return decode[struct {
			Device DeviceView `json:"device"`
		}](t, body).Device
	}
	overview := func() overviewResponse {
		t.Helper()
		status, body, _ := doReq(t, client, http.MethodGet, base+"/api/overview", nil, "")
		mustStatus(t, status, http.StatusOK, body)
		return decode[overviewResponse](t, body)
	}
	detailFor := func(id, query string) deviceResponse {
		t.Helper()
		status, body, _ := doReq(t, client, http.MethodGet, base+"/api/devices/"+id+query, nil, "")
		mustStatus(t, status, http.StatusOK, body)
		return decode[deviceResponse](t, body)
	}

	// A overrides with a finite window; B overrides with Forever; C inherits.
	devA := patchDevice(a.DeviceID, map[string]any{"retention_override": 7})
	if devA.RetentionDays != 7 || devA.RetentionOverride == nil || *devA.RetentionOverride != 7 {
		t.Fatalf("finite override not applied: %+v", devA)
	}
	devB := patchDevice(b.DeviceID, map[string]any{"retention_override": 0})
	if devB.RetentionDays != 0 || devB.RetentionOverride == nil || *devB.RetentionOverride != 0 {
		t.Fatalf("forever override not applied: %+v", devB)
	}
	ov := overview()
	byName := map[string]DeviceView{}
	for _, d := range ov.Devices {
		byName[d.Name] = d
	}
	if byName["alpha"].RetentionDays != 7 || byName["alpha"].RetentionOverride == nil || *byName["alpha"].RetentionOverride != 7 {
		t.Fatalf("overview alpha override wrong: %+v", byName["alpha"])
	}
	if byName["bravo"].RetentionDays != 0 || byName["bravo"].RetentionOverride == nil || *byName["bravo"].RetentionOverride != 0 {
		t.Fatalf("overview bravo override wrong: %+v", byName["bravo"])
	}
	if byName["charlie"].RetentionDays != 30 || byName["charlie"].RetentionOverride != nil {
		t.Fatalf("overview charlie should inherit: %+v", byName["charlie"])
	}

	// Changing the global default changes inherit devices only.
	status, body, _ = doReq(t, client, http.MethodPatch, base+"/api/settings", map[string]any{"retention_days": 45}, "")
	mustStatus(t, status, http.StatusOK, body)
	ov = overview()
	for _, d := range ov.Devices {
		byName[d.Name] = d
	}
	if byName["alpha"].RetentionDays != 7 || byName["bravo"].RetentionDays != 0 || byName["charlie"].RetentionDays != 45 || byName["charlie"].RetentionOverride != nil {
		t.Fatalf("global change should not affect overrides: %+v", byName)
	}

	// Ranges and custom windows follow each machine's effective retention.
	dA := detailFor(a.DeviceID, "?range=90d")
	if dA.Series.Range != "7d" || dA.Series.Since != now-7*daySeconds || rangeKeys(dA.Ranges) != "15m,1h,6h,24h,7d" {
		t.Fatalf("alpha should clamp to its 7d override: range=%q since=%d ranges=%s", dA.Series.Range, dA.Series.Since, rangeKeys(dA.Ranges))
	}
	dA = detailFor(a.DeviceID, "?from=10&to="+itoa(now+500))
	if dA.Series.Since != now-7*daySeconds || dA.Series.Until != now {
		t.Fatalf("alpha custom window should clamp to 7d override: %+v", dA.Series)
	}
	dB := detailFor(b.DeviceID, "?range=90d")
	if dB.Series.Range != "90d" || dB.Series.Since != now-90*daySeconds || rangeKeys(dB.Ranges) != "15m,1h,6h,24h,7d,30d,90d,180d,365d" {
		t.Fatalf("bravo forever should not clamp: range=%q since=%d ranges=%s", dB.Series.Range, dB.Series.Since, rangeKeys(dB.Ranges))
	}
	dB = detailFor(b.DeviceID, "?from=-50&to="+itoa(now+500))
	if dB.Series.Since != 0 || dB.Series.Until != now {
		t.Fatalf("bravo forever custom window should clamp to [0, now]: %+v", dB.Series)
	}
	dC := detailFor(c.DeviceID, "?range=90d")
	if dC.Series.Range != "45d" || dC.Series.Since != now-45*daySeconds || rangeKeys(dC.Ranges) != "15m,1h,6h,24h,7d,30d,45d" {
		t.Fatalf("charlie should follow global 45d: range=%q since=%d ranges=%s", dC.Series.Range, dC.Series.Since, rangeKeys(dC.Ranges))
	}
	dC = detailFor(c.DeviceID, "?from=10&to="+itoa(now+500))
	if dC.Series.Since != now-45*daySeconds || dC.Series.Until != now {
		t.Fatalf("charlie custom window should clamp to global 45d: %+v", dC.Series)
	}

	// PATCHes that omit retention_override preserve it; null clears it back to inherit.
	devA = patchDevice(a.DeviceID, map[string]any{"name": "alpha-renamed"})
	if devA.Name != "alpha-renamed" || devA.RetentionOverride == nil || *devA.RetentionOverride != 7 {
		t.Fatalf("rename should preserve retention override: %+v", devA)
	}
	devB = patchDevice(b.DeviceID, map[string]any{"interval_override": 10})
	if devB.RetentionOverride == nil || *devB.RetentionOverride != 0 || devB.IntervalOverride == nil || *devB.IntervalOverride != 10 {
		t.Fatalf("interval patch should preserve forever override: %+v", devB)
	}
	devA = patchDevice(a.DeviceID, map[string]any{"retention_override": nil})
	if devA.RetentionDays != 45 || devA.RetentionOverride != nil {
		t.Fatalf("null should clear override back to global: %+v", devA)
	}
	dA = detailFor(a.DeviceID, "?range=90d")
	if dA.Series.Range != "45d" || rangeKeys(dA.Ranges) != "15m,1h,6h,24h,7d,30d,45d" {
		t.Fatalf("cleared alpha should follow global 45d: range=%q ranges=%s", dA.Series.Range, rangeKeys(dA.Ranges))
	}

	// clearing is also valid when it is the only field in the PATCH.
	devB = patchDevice(b.DeviceID, map[string]any{"retention_override": 365})
	if devB.RetentionDays != 365 || devB.RetentionOverride == nil || *devB.RetentionOverride != 365 {
		t.Fatalf("365d override failed: %+v", devB)
	}
	devB = patchDevice(b.DeviceID, map[string]any{"retention_override": nil})
	if devB.RetentionDays != 45 || devB.RetentionOverride != nil {
		t.Fatalf("forever override should clear back to inherit: %+v", devB)
	}

	// Garbage and out-of-range overrides are rejected without changing state.
	patchDevice(a.DeviceID, map[string]any{"retention_override": 0})
	for _, payload := range []map[string]any{
		{"retention_override": -1},
		{"retention_override": 366},
		{"retention_override": 1.5},
		{"retention_override": "forever"},
		{"retention_override": true},
		{"retention_override": []int{7}},
		{"retention_override": map[string]int{"days": 7}},
		{},
	} {
		status, body, _ = doReq(t, client, http.MethodPatch, base+"/api/devices/"+a.DeviceID, payload, "")
		mustStatus(t, status, http.StatusBadRequest, body)
	}
	// Devices are ordered by name; find alpha.
	for _, d := range overview().Devices {
		if d.ID == a.DeviceID {
			devA = d
		}
	}
	if devA.RetentionDays != 0 || devA.RetentionOverride == nil || *devA.RetentionOverride != 0 {
		t.Fatalf("invalid PATCH changed retention override: %+v", devA)
	}

	// Retention changes still require authentication and same-origin CSRF checks.
	unauth := &http.Client{}
	status, body, _ = doReq(t, unauth, http.MethodPatch, base+"/api/devices/"+a.DeviceID, map[string]any{"retention_override": 7}, "")
	mustStatus(t, status, http.StatusUnauthorized, body)
	status, body, _ = doReq(t, unauth, http.MethodPatch, base+"/api/settings", map[string]any{"retention_days": 0}, "")
	mustStatus(t, status, http.StatusUnauthorized, body)

	req, _ := http.NewRequest(http.MethodPatch, base+"/api/devices/"+a.DeviceID, strings.NewReader(`{"retention_override":7}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin retention PATCH = %d, want 403", resp.StatusCode)
	}
}

func itoa(v int64) string {
	return strconv.FormatInt(v, 10)
}

func remainingReportTS(t *testing.T, s *Store, deviceID string) []int64 {
	t.Helper()
	rows, err := s.db.Query(`SELECT ts FROM reports WHERE device_id = ? ORDER BY ts`, deviceID)
	if err != nil {
		t.Fatalf("query reports: %v", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var ts int64
		if err := rows.Scan(&ts); err != nil {
			t.Fatalf("scan report: %v", err)
		}
		out = append(out, ts)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows reports: %v", err)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func equalTS(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestPruneExpiredReportsUsesEffectiveRetention(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	settings, err := s.GetSettings(ctx)
	if err != nil {
		t.Fatalf("GetSettings: %v", err)
	}
	if settings.RetentionDays != 30 {
		t.Fatalf("default retention = %d, want 30", settings.RetentionDays)
	}
	newDevice := func(name string, override *int) string {
		t.Helper()
		d, err := s.CreateDevice(ctx, name, "enroll-hash-"+name, 1000)
		if err != nil {
			t.Fatalf("CreateDevice %s: %v", name, err)
		}
		if override != nil {
			if _, err := s.UpdateDevice(ctx, d.ID, nil, false, nil, true, override); err != nil {
				t.Fatalf("set override %s: %v", name, err)
			}
		}
		return d.ID
	}
	insertReport := func(deviceID string, ts int64) {
		t.Helper()
		if _, err := s.db.ExecContext(ctx, `INSERT INTO reports (device_id, ts, cpu, mem, disk) VALUES (?, ?, 1, 2, 3)`, deviceID, ts); err != nil {
			t.Fatalf("insert report: %v", err)
		}
	}
	setGlobal := func(days int) {
		t.Helper()
		st, err := s.GetSettings(ctx)
		if err != nil {
			t.Fatalf("GetSettings: %v", err)
		}
		st.RetentionDays = days
		if _, err := s.UpdateSettings(ctx, st); err != nil {
			t.Fatalf("UpdateSettings: %v", err)
		}
	}
	prune := func(now int64) int64 {
		t.Helper()
		n, err := s.PruneExpiredReports(ctx, now)
		if err != nil {
			t.Fatalf("PruneExpiredReports: %v", err)
		}
		return n
	}

	seven := 7
	ninety := 90
	forever := retentionForever
	inheritID := newDevice("inherit", nil)
	shortID := newDevice("short", &seven)
	foreverID := newDevice("forever", &forever)
	longID := newDevice("long", &ninety)

	now := int64(1_800_000_000)
	day := daySeconds
	inheritTS := []int64{now - 40*day, now - 30*day - 1, now - 30*day, now - 10*day, now - 1*day}
	shortTS := []int64{now - 40*day, now - 20*day, now - 10*day, now - 3*day}
	foreverTS := []int64{now - 400*day, now - 40*day}
	longTS := []int64{now - 100*day, now - 40*day}
	for _, ts := range inheritTS {
		insertReport(inheritID, ts)
	}
	for _, ts := range shortTS {
		insertReport(shortID, ts)
	}
	for _, ts := range foreverTS {
		insertReport(foreverID, ts)
	}
	for _, ts := range longTS {
		insertReport(longID, ts)
	}

	// Global 30d: inherit keeps boundary and newer, short drops >7d, long drops
	// >90d, forever keeps everything.
	if got := prune(now); got != 6 {
		t.Fatalf("first prune deleted %d rows, want 6", got)
	}
	if got, want := remainingReportTS(t, s, inheritID), []int64{now - 30*day, now - 10*day, now - 1*day}; !equalTS(got, want) {
		t.Fatalf("inherit remaining = %v, want %v", got, want)
	}
	if got, want := remainingReportTS(t, s, shortID), []int64{now - 3*day}; !equalTS(got, want) {
		t.Fatalf("short remaining = %v, want %v", got, want)
	}
	if got := remainingReportTS(t, s, foreverID); !equalTS(got, foreverTS) {
		t.Fatalf("forever remaining = %v, want %v", got, foreverTS)
	}
	if got, want := remainingReportTS(t, s, longID), []int64{now - 40*day}; !equalTS(got, want) {
		t.Fatalf("long remaining = %v, want %v", got, want)
	}

	// Lowering the global default to 5d prunes inherit devices on the next run
	// without touching devices with their own overrides.
	setGlobal(5)
	if got := prune(now); got != 2 {
		t.Fatalf("second prune deleted %d rows, want 2", got)
	}
	if got := remainingReportTS(t, s, inheritID); !equalTS(got, []int64{now - 1*day}) {
		t.Fatalf("inherit after global 5d = %v", got)
	}
	if got := remainingReportTS(t, s, shortID); !equalTS(got, []int64{now - 3*day}) {
		t.Fatalf("short override should ignore global 5d: %v", got)
	}
	if got := remainingReportTS(t, s, longID); !equalTS(got, []int64{now - 40*day}) {
		t.Fatalf("long override should ignore global 5d: %v", got)
	}

	// Global Forever skips inherit devices; a finite 90d device override still
	// prunes by its own limit. A device switched to Forever is also skipped.
	setGlobal(0)
	if _, err := s.UpdateDevice(ctx, shortID, nil, false, nil, true, &forever); err != nil {
		t.Fatalf("set short to forever: %v", err)
	}
	insertReport(inheritID, now-100*day)
	insertReport(longID, now-95*day)
	if got := prune(now); got != 1 {
		t.Fatalf("third prune deleted %d rows, want 1", got)
	}
	if got, want := remainingReportTS(t, s, inheritID), []int64{now - 100*day, now - 1*day}; !equalTS(got, want) {
		t.Fatalf("inherit with global forever = %v, want %v", got, want)
	}
	if got := remainingReportTS(t, s, foreverID); !equalTS(got, foreverTS) {
		t.Fatalf("forever device was pruned: %v", got)
	}
	if got := remainingReportTS(t, s, longID); !equalTS(got, []int64{now - 40*day}) {
		t.Fatalf("long finite override should still prune under global forever: %v", got)
	}

	// Clearing an override back to inherit applies the global limit next run,
	// while the finite 90d override remains independent of global 5d.
	setGlobal(5)
	if _, err := s.UpdateDevice(ctx, shortID, nil, false, nil, true, nil); err != nil {
		t.Fatalf("clear short override: %v", err)
	}
	later := now + 10*day
	if got := prune(later); got != 3 {
		t.Fatalf("fourth prune deleted %d rows, want 3", got)
	}
	if got := remainingReportTS(t, s, inheritID); len(got) != 0 {
		t.Fatalf("inherit should be empty under 5d at later now: %v", got)
	}
	if got := remainingReportTS(t, s, shortID); len(got) != 0 {
		t.Fatalf("cleared override should follow global 5d: %v", got)
	}
	if got := remainingReportTS(t, s, foreverID); !equalTS(got, foreverTS) {
		t.Fatalf("forever device changed: %v", got)
	}
	if got := remainingReportTS(t, s, longID); !equalTS(got, []int64{now - 40*day}) {
		t.Fatalf("long 90d override should keep %d-old report: %v", 50*day, got)
	}
}

func TestMigrateFromV3ToV4(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v3.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	// Exact schema v3: privacy/sessions + covering index, no retention override.
	raw := `
CREATE TABLE settings (key TEXT PRIMARY KEY, value INTEGER NOT NULL);
INSERT INTO settings(key, value) VALUES ('interval_seconds',30),('offline_after_misses',3),('retention_days',30),('config_version',1);
CREATE TABLE devices (
	id TEXT PRIMARY KEY, name TEXT NOT NULL COLLATE NOCASE UNIQUE, token_hash TEXT NOT NULL UNIQUE,
	enroll_key_hash TEXT, created_at INTEGER NOT NULL, last_seen INTEGER, last_ip TEXT NOT NULL DEFAULT '',
	hostname TEXT NOT NULL DEFAULT '', os TEXT NOT NULL DEFAULT '', kernel TEXT NOT NULL DEFAULT '',
	arch TEXT NOT NULL DEFAULT '', agent_version TEXT NOT NULL DEFAULT '', interval_override INTEGER
);
CREATE UNIQUE INDEX idx_devices_enroll_key_hash ON devices(enroll_key_hash) WHERE enroll_key_hash IS NOT NULL;
CREATE TABLE reports (
	id INTEGER PRIMARY KEY AUTOINCREMENT, device_id TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
	ts INTEGER NOT NULL, cpu REAL NOT NULL, mem REAL NOT NULL, disk REAL NOT NULL,
	mem_used INTEGER NOT NULL DEFAULT 0, mem_total INTEGER NOT NULL DEFAULT 0,
	disk_used INTEGER NOT NULL DEFAULT 0, disk_total INTEGER NOT NULL DEFAULT 0,
	load1 REAL NOT NULL DEFAULT 0, uptime INTEGER NOT NULL DEFAULT 0, cores INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX idx_reports_device_ts_metrics ON reports(device_id, ts, id, cpu, mem, disk, load1);
CREATE INDEX idx_reports_ts ON reports(ts);
CREATE TABLE device_processes (device_id TEXT PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE, top_cpu TEXT NOT NULL DEFAULT '[]', top_mem TEXT NOT NULL DEFAULT '[]');
CREATE TABLE sessions (token_hash TEXT PRIMARY KEY, password_fp TEXT NOT NULL, created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL);
CREATE INDEX idx_sessions_expires_at ON sessions(expires_at);
INSERT INTO devices (id, name, token_hash, created_at, last_seen, hostname, interval_override) VALUES ('v3device00000001', 'legacy-v3', 'legacyhash3', 1000, 2000, 'legacy-v3', 60);
INSERT INTO reports (device_id, ts, cpu, mem, disk, load1, cores) VALUES ('v3device00000001', 2000, 12.5, 42.5, 61.2, 0.4, 4);
PRAGMA user_version = 3;`
	if _, err := db.Exec(raw); err != nil {
		db.Close()
		t.Fatalf("seed v3 schema: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := openStore(path)
	if err != nil {
		t.Fatalf("openStore migrate v3: %v", err)
	}
	defer store.Close()
	var version, hasRetention int
	if err := store.db.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil || version != 4 || schemaVersion != 4 {
		t.Fatalf("user_version = %d (err %v), want %d (schemaVersion 4)", version, err, schemaVersion)
	}
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('devices') WHERE name = 'retention_override'`).Scan(&hasRetention); err != nil || hasRetention != 1 {
		t.Fatalf("retention_override column missing after v3 migration: %d %v", hasRetention, err)
	}
	dev, err := store.GetDevice(context.Background(), "v3device00000001")
	if err != nil {
		t.Fatalf("GetDevice after v3 migration: %v", err)
	}
	if dev.Name != "legacy-v3" || dev.IntervalOverride == nil || *dev.IntervalOverride != 60 || dev.RetentionOverride != nil {
		t.Fatalf("v3 device fields not preserved/inherited: %+v", dev)
	}
	// Existing data still loads and existing devices inherit global retention.
	if latest, err := store.GetLatestReport(context.Background(), dev.ID); err != nil || latest == nil || latest.CPU != 12.5 {
		t.Fatalf("GetLatestReport after v3 migration: %v, %+v", err, latest)
	}
	if pts, err := store.QuerySeries(context.Background(), dev.ID, 0, 3600, 600); err != nil || len(pts) != 1 || pts[0].CPU != 12.5 {
		t.Fatalf("QuerySeries after v3 migration: %v, %+v", err, pts)
	}
	eff := effectiveRetentionDays(*dev, Settings{RetentionDays: 30})
	if eff != 30 {
		t.Fatalf("legacy device effective retention = %d, want 30", eff)
	}

	// The new column stores, updates, and clears overrides (including Forever).
	forever := retentionForever
	if _, err := store.UpdateDevice(context.Background(), dev.ID, nil, false, nil, true, &forever); err != nil {
		t.Fatalf("set forever override: %v", err)
	}
	dev, err = store.GetDevice(context.Background(), dev.ID)
	if err != nil || dev.RetentionOverride == nil || *dev.RetentionOverride != 0 {
		t.Fatalf("forever override not persisted: %+v %v", dev, err)
	}
	seven := 7
	if _, err := store.UpdateDevice(context.Background(), dev.ID, nil, false, nil, true, &seven); err != nil {
		t.Fatalf("set finite override: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close migrated store: %v", err)
	}
	reopened, err := openStore(path)
	if err != nil {
		t.Fatalf("reopen v4 store: %v", err)
	}
	defer reopened.Close()
	if version := func() int {
		var v int
		_ = reopened.db.QueryRow(`PRAGMA user_version`).Scan(&v)
		return v
	}(); version != 4 {
		t.Fatalf("reopened user_version = %d, want 4", version)
	}
	dev, err = reopened.GetDevice(context.Background(), "v3device00000001")
	if err != nil || dev.RetentionOverride == nil || *dev.RetentionOverride != 7 {
		t.Fatalf("override not preserved after reopen: %+v %v", dev, err)
	}
	if _, err := reopened.UpdateDevice(context.Background(), dev.ID, nil, false, nil, true, nil); err != nil {
		t.Fatalf("clear override: %v", err)
	}
	dev, err = reopened.GetDevice(context.Background(), dev.ID)
	if err != nil || dev.RetentionOverride != nil {
		t.Fatalf("override not cleared: %+v %v", dev, err)
	}
}
