package adbw

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// adb runs an adb command and returns everything it printed. adb exits 0 on
// many failures, so callers look at the text.
func adb(timeout time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, cfg.ADB, args...)
	// An adb command may start the server, which would hold the pipe open.
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.Env = append(os.Environ(), "ADB_MDNS_AUTO_CONNECT=0")
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return string(out), fmt.Errorf("adb %s timed out", args[0])
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	return strings.TrimSpace(string(out)), err
}

// transport is one line of `adb devices`: a way adb can reach a device.
type transport struct {
	ID    string // what adb -s takes: a serial, host:port or mDNS name
	State string // device, offline, unauthorized…
	Model string
}

func (t transport) online() bool   { return t.State == "device" }
func (t transport) emulator() bool { return strings.HasPrefix(t.ID, "emulator-") }
func (t transport) mdns() bool     { return strings.Contains(t.ID, "._adb") }

// addr is the address of a Wi-Fi transport.
func (t transport) addr() (netip.AddrPort, bool) {
	ap, err := netip.ParseAddrPort(t.ID)
	return ap, err == nil
}

func (t transport) wifi() bool {
	if t.mdns() {
		return true
	}
	if _, ok := t.addr(); ok {
		return true
	}
	host, port, err := net.SplitHostPort(t.ID) // connected by host name
	_, perr := strconv.Atoi(port)
	return err == nil && perr == nil && host != ""
}

func transports() ([]transport, error) {
	out, err := adb(8*time.Second, "devices", "-l")
	if err != nil {
		return nil, errors.New(firstLine(out, err))
	}
	return parseDevices(out), nil
}

func parseDevices(out string) []transport {
	var ts []transport
	started := false
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, "List of devices") {
			started = true
			continue
		}
		f := strings.Fields(line)
		if !started || len(f) < 2 {
			continue
		}
		t := transport{ID: f[0], State: f[1]}
		for _, kv := range f[2:] {
			if v, ok := strings.CutPrefix(kv, "model:"); ok {
				t.Model = clean(strings.ReplaceAll(v, "_", "-"))
			}
		}
		ts = append(ts, t)
	}
	return ts
}

func firstLine(out string, err error) string {
	s, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	if s == "" && err != nil {
		s = err.Error()
	}
	return clean80(s)
}

func clean80(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, s)
	if len(s) > 160 {
		s = s[:160]
	}
	return s
}

// details are what a connected phone says about itself.
type details struct {
	Serial, Name, Model string
	KeepsPairings       bool // it doesn't forget computers after a week unused
}

// ask reads a phone's details. An answer also proves the connection works.
func ask(id string) (details, bool) {
	out, err := adb(5*time.Second, "-s", id, "shell",
		"getprop ro.serialno; getprop ro.product.model; settings get global device_name; settings get global adb_allowed_connection_time")
	f := strings.Split(strings.ReplaceAll(out, "\r", ""), "\n")
	if err != nil || len(f) < 4 || clean(f[0]) == "" {
		return details{}, false
	}
	d := details{Serial: clean(f[0]), Model: clean(f[1]), Name: clean(f[2]), KeepsPairings: clean(f[3]) == "0"}
	if d.Name == "" || d.Name == "null" {
		d.Name = d.Model
	}
	return d, true
}

// ---------------------------------------------------------------- connect --

var (
	errUnreachable = errors.New("doesn't answer")
	errUnpaired    = errors.New("isn't paired with this Mac")
	errServer      = errors.New("the adb server can't reach the local network")
)

// connect makes adb connect to an address that is known to answer.
func connect(at netip.AddrPort) error {
	out, err := adb(12*time.Second, "connect", at.String())
	switch classifyConnect(out) {
	case nil:
		if err == nil {
			return nil
		}
		return errors.New(firstLine(out, err))
	case errServer:
		return errServer
	default:
		_, _ = adb(3*time.Second, "disconnect", at.String())
		return errUnpaired
	}
}

// classifyConnect reads adb's answer to `adb connect`. For a computer the
// phone doesn't know, adb says only "failed to connect", with no reason; a
// reason means the server itself couldn't get through.
func classifyConnect(out string) error {
	l := strings.ToLower(out)
	switch {
	case strings.Contains(l, "no route to host"), strings.Contains(l, "network is unreachable"),
		strings.Contains(l, "operation not permitted"):
		return errServer
	case strings.Contains(l, "failed to"), strings.Contains(l, "unauthorized"), strings.Contains(l, "cannot connect"):
		return errUnpaired
	case strings.Contains(l, "connected to"):
		return nil
	}
	return errUnpaired
}

// dialFirst returns the best address that accepts a connection. Addresses
// come best first, each gets a short head start over the next.
func dialFirst(ctx context.Context, addrs []netip.Addr, port int, timeout time.Duration) (netip.AddrPort, bool) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	type result struct {
		at netip.AddrPort
		ok bool
	}
	results := make(chan result, len(addrs))
	for i, ip := range addrs {
		at := netip.AddrPortFrom(ip, uint16(port))
		go func() {
			select {
			case <-time.After(time.Duration(i) * 300 * time.Millisecond):
			case <-ctx.Done():
			}
			c, err := (&net.Dialer{}).DialContext(ctx, "tcp", at.String())
			if err == nil {
				c.Close()
			}
			results <- result{at, err == nil}
		}()
	}
	for range addrs {
		if r := <-results; r.ok {
			return r.at, true
		}
	}
	return netip.AddrPort{}, false
}

// ----------------------------------------------------------------- server --

// adbw starts the adb server with adb's own Wi-Fi auto-connect off. That
// feature connects over IPv4 a moment after adbw has connected over IPv6; the
// phone is then listed twice and plain `adb shell` refuses to choose.
//
// A server started by something else is replaced, but only while no device is
// using it.

func serverPID() string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, cfg.Lsof, "-nP", "-iTCP:"+cfg.ServerPort, "-sTCP:LISTEN", "-t").Output()
	pid, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return pid
}

func startServer() error {
	out, err := adb(15*time.Second, "start-server")
	if err != nil {
		return fmt.Errorf("adb server didn't start: %s", firstLine(out, err))
	}
	_ = writeFileAtomic(cfg.ServerFile(), []byte(serverPID()+"\n"), 0o600)
	return nil
}

// ensureServer gets a working adb server, and reports whether it is new.
func ensureServer() (fresh bool, err error) {
	if cfg.RemoteServer {
		return false, nil
	}
	defer lock("server")()
	pid := serverPID()
	if pid == "" {
		return true, startServer()
	}
	mine, _ := os.ReadFile(cfg.ServerFile())
	ts, terr := transports()
	if terr == nil && (strings.TrimSpace(string(mine)) == pid || anyOnline(ts)) {
		return false, nil
	}
	return true, replaceServer(pid)
}

// restartServer replaces a server that can't connect. It reports false when
// the server has devices in use and must stay.
func restartServer() (bool, error) {
	if cfg.RemoteServer {
		return false, nil
	}
	defer lock("server")()
	if ts, err := transports(); err == nil && anyOnline(ts) {
		return false, nil
	}
	return true, replaceServer(serverPID())
}

func replaceServer(pid string) error {
	_, _ = adb(5*time.Second, "kill-server")
	for i := 0; i < 20 && pid != "" && serverPID() == pid; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if n, err := strconv.Atoi(pid); err == nil && n > 1 && serverPID() == pid {
		if p, err := os.FindProcess(n); err == nil { // hung, or too old to listen
			_ = p.Kill()
			time.Sleep(200 * time.Millisecond)
		}
	}
	return startServer()
}

func anyOnline(ts []transport) bool {
	for _, t := range ts {
		if t.online() {
			return true
		}
	}
	return false
}

// ------------------------------------------------------------------- pair --

var pairedGUID = regexp.MustCompile(`\[guid=([^\]]+)\]`)

// pair runs `adb pair` and returns the instance name the phone will
// advertise for connections.
func pair(at netip.AddrPort, secret string) (inst string, err error) {
	out, err := adb(20*time.Second, "pair", at.String(), secret)
	if strings.Contains(out, "Successfully paired") {
		if m := pairedGUID.FindStringSubmatch(out); m != nil {
			inst = m[1]
		}
		return inst, nil
	}
	return "", errors.New(firstLine(out, err))
}
