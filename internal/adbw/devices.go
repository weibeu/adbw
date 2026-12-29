package adbw

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
)

// device is something adb is connected to now.
type device struct {
	ID string // for adb -s
	phone
	Via string
}

const (
	viaWiFi     = "Wi-Fi"
	viaUSB      = "USB"
	viaEmulator = "emulator"
)

// devices lists connected devices, each once: USB wins over Wi-Fi.
func devices() ([]device, error) {
	ts, err := transports()
	if err != nil {
		return nil, err
	}
	b := loadBook()
	found := make([]*device, len(ts))
	var wg sync.WaitGroup
	for i, t := range ts {
		if !t.online() {
			continue
		}
		d := &device{ID: t.ID, Via: viaUSB}
		switch {
		case t.emulator():
			d.Via = viaEmulator
		case t.wifi():
			d.Via = viaWiFi
		}
		for _, p := range b.Phones {
			if d.Via == viaWiFi && p.Addr == t.ID || d.Via == viaUSB && p.Serial == t.ID {
				d.phone = p
			}
		}
		found[i] = d
		if d.Serial == "" {
			wg.Go(func() {
				got, ok := ask(t.ID)
				if !ok {
					got = details{Serial: clean(t.ID), Name: cmp.Or(t.Model, clean(t.ID)), Model: t.Model}
				}
				d.phone = phone{Serial: got.Serial, Name: got.Name, Model: got.Model}
				if d.Via == viaEmulator {
					d.Serial = t.ID // emulators share made-up serials
				}
			})
		}
	}
	wg.Wait()
	var out []device
	for _, d := range found {
		if d == nil {
			continue
		}
		if i := slices.IndexFunc(out, func(o device) bool { return o.Serial == d.Serial }); i >= 0 {
			if d.Via == viaUSB {
				out[i] = *d
			}
			continue
		}
		out = append(out, *d)
	}
	return out, nil
}

// pickPhone returns the adb -s value for the phone the user means, connecting
// it first if needed.
func pickPhone(which string) (string, error) {
	ds, err := devices()
	if err != nil {
		if _, err = ensureServer(); err != nil {
			return "", err
		}
		if ds, err = devices(); err != nil {
			return "", err
		}
	}
	b := loadBook()
	if which == "" && b.get(b.Default) != nil {
		which = b.Default
	}
	if which != "" {
		var online []phone
		for _, d := range ds {
			online = append(online, d.phone)
		}
		// A phone adbw knows comes before a looser match among what's online.
		p, err := find(b.Phones, which)
		if err != nil {
			p, err = find(online, which)
		}
		if err == nil {
			ds = slices.DeleteFunc(ds, func(d device) bool { return d.Serial != p.Serial })
			which = p.Serial
		} else if strings.Contains(err.Error(), "be more specific") {
			return "", err
		} else {
			ds = nil
		}
	}
	if len(ds) > 1 {
		if ds, err = choose(ds); err != nil {
			return "", err
		}
	}
	if len(ds) == 1 {
		if answers(ds[0]) {
			return ds[0].ID, nil
		}
		_, _ = adb(3*time.Second, "disconnect", ds[0].ID)
		which = ds[0].Serial
	}

	want, err := wanted(which)
	if err != nil {
		return "", err
	}
	out := search(want, false)
	if err := show(out); err != nil {
		return "", err
	}
	ds = nil
	for _, p := range out.Connected {
		ds = append(ds, device{ID: p.Addr, phone: p, Via: viaWiFi})
	}
	if len(ds) > 1 {
		if ds, err = choose(ds); err != nil {
			return "", err
		}
	}
	return ds[0].ID, nil
}

// answers checks a Wi-Fi phone is still there. adb can list one as connected
// for minutes after it left, and commands would hang.
func answers(d device) bool {
	at, err := netip.ParseAddrPort(d.ID)
	if d.Via != viaWiFi || err != nil {
		return true
	}
	_, ok := dialFirst(context.Background(), []netip.Addr{at.Addr()}, int(at.Port()), 2*time.Second)
	return ok
}

func choose(ds []device) ([]device, error) {
	if !interactive() {
		var ps []phone
		for _, d := range ds {
			ps = append(ps, d.phone)
		}
		return nil, fmt.Errorf("several phones are connected (%s); choose with -p, or set one with: adbw use <phone>", names(ps))
	}
	var opts []huh.Option[int]
	for i, d := range ds {
		label := d.Name
		if d.Model != "" && d.Model != d.Name {
			label += " (" + d.Model + ")"
		}
		opts = append(opts, huh.NewOption(label, i))
	}
	i := 0
	err := huh.NewForm(huh.NewGroup(
		huh.NewSelect[int]().Title("Which phone?").Description("To stop asking: adbw use <phone>").Options(opts...).Value(&i),
	)).WithOutput(os.Stderr).WithShowHelp(false).Run()
	if err != nil {
		return nil, err
	}
	return ds[i : i+1], nil
}

func execADB(args []string) error {
	env := append(os.Environ(), "ADB_MDNS_AUTO_CONNECT=0")
	err := syscall.Exec(cfg.ADB, append([]string{"adb"}, args...), env)
	return fmt.Errorf("running %s: %w", cfg.ADB, err)
}

// --------------------------------------------------------------------- ls --

// lsRow is one line of `adbw ls`, and its --json form.
type lsRow struct {
	Name     string     `json:"name"`
	Model    string     `json:"model,omitempty"`
	Serial   string     `json:"serial"`
	Status   string     `json:"status"` // connected | nearby | away
	Via      string     `json:"via,omitempty"`
	ID       string     `json:"adb_id,omitempty"` // for adb -s
	Default  bool       `json:"default"`
	LastSeen *time.Time `json:"last_seen,omitempty"`
}

const (
	statusConnected = "connected"
	statusNearby    = "nearby" // wireless debugging is on, but not connected
	statusAway      = "away"
)

func gatherRows() (rows []lsRow, strangers int, err error) {
	// Who is advertising, while adb is asked who is connected.
	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	near := map[string]bool{}
	scan := make(chan error, 1)
	go func() {
		scan <- browse(ctx, connectService, func(inst string, up bool) { near[serialOf(inst)] = up })
	}()
	ds, err := devices()
	if serr := <-scan; err == nil && errors.Is(serr, errBlocked) {
		err = serr
	}
	if err != nil {
		return nil, 0, err
	}
	b := loadBook()
	rows = []lsRow{}
	for _, d := range ds {
		rows = append(rows, lsRow{
			Name: d.Name, Model: d.Model, Serial: d.Serial, Status: statusConnected,
			Via: d.Via, ID: d.ID, Default: d.Serial == b.Default,
		})
	}
	listed := func(serial string) bool {
		return slices.ContainsFunc(rows, func(r lsRow) bool { return r.Serial == serial })
	}
	for _, p := range b.Phones {
		if listed(p.Serial) {
			continue
		}
		r := lsRow{Name: p.Name, Model: p.Model, Serial: p.Serial, Status: statusAway, Default: p.Serial == b.Default}
		if near[p.Serial] {
			r.Status = statusNearby
		} else {
			seen := p.Seen
			r.LastSeen = &seen
		}
		rows = append(rows, r)
	}
	for serial, up := range near {
		if up && !listed(serial) {
			strangers++
		}
	}
	rank := map[string]int{statusConnected: 0, statusNearby: 1, statusAway: 2}
	slices.SortStableFunc(rows, func(x, y lsRow) int { return cmp.Compare(rank[x.Status], rank[y.Status]) })
	return rows, strangers, nil
}

func renderLs(rows []lsRow, now time.Time) string {
	t := table.New().
		Border(lipgloss.NormalBorder()).
		BorderTop(false).BorderBottom(false).BorderLeft(false).BorderRight(false).
		BorderColumn(false).BorderHeader(true).
		BorderStyle(stDim).
		Headers("PHONE", "MODEL", "STATUS", "").
		StyleFunc(func(row, col int) lipgloss.Style {
			s := lipgloss.NewStyle()
			if col < 3 {
				s = s.PaddingRight(2)
			}
			if row == table.HeaderRow {
				return s.Inherit(stHeader)
			}
			return s
		})
	for _, r := range rows {
		status := ""
		switch r.Status {
		case statusConnected:
			status = stGreen.Render("connected") + stDim.Render(" · "+r.Via)
		case statusNearby:
			status = stYellow.Render("nearby, not connected")
		default:
			status = stDim.Render("away · seen " + fmtAgo(*r.LastSeen, now))
		}
		def := ""
		if r.Default {
			def = stDim.Render("default")
		}
		t.Row(bold(r.Name), stDim.Render(r.Model), status, def)
	}
	return t.Render()
}

func fmtAgo(t, now time.Time) string {
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}
