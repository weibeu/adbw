package adbw

import (
	"bufio"
	"context"
	"errors"
	"net/netip"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Android advertises wireless debugging over mDNS: one service while it is
// on, another while its pairing dialog is open. adbw asks macOS's resolver
// (through dns-sd) and not the network directly, because the resolver
// remembers phones that don't answer every query.
const (
	connectService = "_adb-tls-connect._tcp"
	pairingService = "_adb-tls-pairing._tcp"
)

// ad is one advertised service, resolved.
type ad struct {
	Instance string // adb-<serial>-<random>
	Serial   string
	Name     string // what the owner calls the phone; Android 13+ or so
	Port     int
	Addrs    []netip.Addr // best first, see sortAddrs
}

var errBlocked = errors.New("macOS is blocking local network access")

// dnssd runs dns-sd, which never exits by itself, passing each line to fn
// until fn returns false or ctx ends.
func dnssd(ctx context.Context, fn func(line string) bool, args ...string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, cfg.DNSSD, args...)
	cmd.WaitDelay = time.Second
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return err
	}
	blocked := false
	for sc := bufio.NewScanner(out); sc.Scan(); {
		line := sc.Text()
		if strings.Contains(line, "-65570") || strings.Contains(line, "PolicyDenied") {
			blocked = true
			break
		}
		if !fn(line) {
			break
		}
	}
	cancel()
	_ = cmd.Wait()
	if blocked {
		return errBlocked
	}
	return nil
}

// browse calls fn whenever an instance of service appears or goes away, until
// ctx ends. A phone reachable over two networks counts as one.
func browse(ctx context.Context, service string, fn func(instance string, up bool)) error {
	seenOn := map[string]map[string]bool{}
	return dnssd(ctx, func(line string) bool {
		inst, iface, up, ok := parseBrowse(line, service)
		if !ok {
			return true
		}
		on := seenOn[inst]
		if on == nil {
			on = map[string]bool{}
			seenOn[inst] = on
		}
		before := len(on)
		if up {
			on[iface] = true
			// Repeated: the phone announced itself again.
			fn(inst, true)
		} else {
			delete(on, iface)
			if before > 0 && len(on) == 0 {
				fn(inst, false)
			}
		}
		return true
	}, "-B", service, "local.")
}

// parseBrowse reads a line like
//
//	19:14:30.670  Add  2  14 local.  _adb-tls-connect._tcp.  adb-R5CT-x1Y2z3
func parseBrowse(line, service string) (inst, iface string, up, ok bool) {
	head, inst, found := strings.Cut(line, " "+service+".")
	f := strings.Fields(head)
	inst = strings.TrimSpace(inst)
	if !found || inst == "" || len(f) < 4 || (f[1] != "Add" && f[1] != "Rmv") {
		return "", "", false, false
	}
	return inst, f[3], f[1] == "Add", true
}

var reachedAt = regexp.MustCompile(`can be reached at (\S+?)\.?:(\d+) \(interface`)

// resolve looks up where an instance is: host and port, then addresses.
func resolve(ctx context.Context, inst, service string) (ad, error) {
	a := ad{Instance: inst, Serial: serialOf(inst)}
	host := ""
	rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := dnssd(rctx, func(line string) bool {
		if m := reachedAt.FindStringSubmatch(line); m != nil {
			host = m[1]
			a.Port, _ = strconv.Atoi(m[2])
			return true // the TXT record is on the next line
		}
		if host != "" {
			a.Name = clean(txtValue(line, "given_name"))
			return false
		}
		return true
	}, "-L", inst, service, "local.")
	if err != nil {
		return a, err
	}
	if host == "" || a.Port <= 0 || a.Port > 65535 {
		return a, errors.New("did not answer")
	}

	// IPv6 and IPv4 answers arrive together; allow a moment for the second.
	actx, acancel := context.WithTimeout(ctx, 3*time.Second)
	defer acancel()
	var settle *time.Timer
	err = dnssd(actx, func(line string) bool {
		if ip, ok := parseAddr(line); ok {
			a.Addrs = append(a.Addrs, ip)
			if settle == nil {
				settle = time.AfterFunc(150*time.Millisecond, acancel)
			}
		}
		return true
	}, "-G", "v4v6", host)
	if err != nil {
		return a, err
	}
	a.Addrs = sortAddrs(a.Addrs)
	if len(a.Addrs) == 0 {
		return a, errors.New("has no address")
	}
	return a, nil
}

// parseAddr reads a line like
//
//	19:14:39.698  Add  40000003  14  Android_1P4E.local.  FE80:0000:…:9ABC%en0  120
func parseAddr(line string) (netip.Addr, bool) {
	f := strings.Fields(line)
	if len(f) < 7 || f[1] != "Add" {
		return netip.Addr{}, false
	}
	ip, err := netip.ParseAddr(f[len(f)-2])
	if err == nil && !ip.IsLinkLocalUnicast() {
		ip = ip.WithZone("") // dns-sd writes %<0> for "none"
	}
	if err != nil || ip.IsUnspecified() || ip.IsLoopback() && !cfg.AllowLoopback || ip.IsMulticast() ||
		(ip.Is6() && ip.IsLinkLocalUnicast() && ip.Zone() == "") {
		return netip.Addr{}, false
	}
	return ip, true
}

// sortAddrs puts IPv6 link-local first. Some phones stop answering ARP while
// asleep, which makes their IPv4 address unreachable; IPv6 keeps working.
func sortAddrs(in []netip.Addr) []netip.Addr {
	var ll, v6, v4 []netip.Addr
	seen := map[netip.Addr]bool{}
	for _, ip := range in {
		switch {
		case seen[ip]:
		case ip.Is4():
			v4 = append(v4, ip)
		case ip.IsLinkLocalUnicast():
			ll = append(ll, ip)
		default:
			v6 = append(v6, ip)
		}
		seen[ip] = true
	}
	return append(append(ll, v6...), v4...)
}

var instanceName = regexp.MustCompile(`^adb-(.+)-[^-]+$`)

// serialOf takes the serial number out of adb-<serial>-<random>.
func serialOf(inst string) string {
	if m := instanceName.FindStringSubmatch(inst); m != nil {
		return clean(m[1])
	}
	return clean(inst)
}

// txtValue finds key in a TXT record as dns-sd prints it: space-separated
// key=value pairs, with special characters backslash-escaped and other bytes
// written as \xHH.
func txtValue(line, key string) string {
	var pairs []string
	var cur []byte
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == ' ':
			pairs = append(pairs, string(cur))
			cur = nil
		case c == '\\' && i+3 < len(line) && line[i+1] == 'x':
			if b, err := strconv.ParseUint(line[i+2:i+4], 16, 8); err == nil {
				cur = append(cur, byte(b))
				i += 3
				continue
			}
			i++
			cur = append(cur, line[i])
		case c == '\\' && i+1 < len(line):
			i++
			cur = append(cur, line[i])
		default:
			cur = append(cur, c)
		}
	}
	for _, p := range append(pairs, string(cur)) {
		if k, v, ok := strings.Cut(p, "="); ok && k == key {
			return v
		}
	}
	return ""
}
