package adbw

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseBrowse(t *testing.T) {
	for _, c := range []struct {
		line, inst, iface string
		up, ok            bool
	}{
		{"19:14:30.670  Add        2  14 local.               _adb-tls-connect._tcp. adb-R5CT-x1Y2z3", "adb-R5CT-x1Y2z3", "14", true, true},
		{"19:14:31.041  Rmv        0  14 local.               _adb-tls-connect._tcp. adb-R5CT-x1Y2z3", "adb-R5CT-x1Y2z3", "14", false, true},
		{"19:14:31.041  Add        2  14 local.               _adb-tls-connect._tcp. adb-R5CT-x1Y2z3 (2)", "adb-R5CT-x1Y2z3 (2)", "14", true, true},
		{"Browsing for _adb-tls-connect._tcp.local.", "", "", false, false},
		{"Timestamp     A/R    Flags  if Domain               Service Type         Instance Name", "", "", false, false},
	} {
		inst, iface, up, ok := parseBrowse(c.line, connectService)
		if inst != c.inst || iface != c.iface || up != c.up || ok != c.ok {
			t.Errorf("%q: got %q %q %v %v", c.line, inst, iface, up, ok)
		}
	}
}

func TestParseAddrAndOrder(t *testing.T) {
	var got []netip.Addr
	for _, l := range []string{
		"DATE: ---Tue 29 Dec 2026---",
		"Timestamp     A/R  Flags         IF  Hostname                               Address                                      TTL",
		"19:14:39.698  Add  40000002      14  Android_1P4E.local.  192.168.1.20  120",
		"19:14:39.698  Add  40000003      14  Android_1P4E.local.  2401:4900:1C5A:0000:0000:0000:0000:0001%<0>  120",
		"19:14:39.698  Add  40000003      14  Android_1P4E.local.  FE80:0000:0000:0000:1234:56FF:FE78:9ABC%en0  120",
		"19:14:39.698  Add  40000003      14  Android_1P4E.local.  FE80:0000:0000:0000:1234:56FF:FE78:9ABC%en0  120",
		"19:14:39.698  Add  40000003      14  Android_1P4E.local.  FE80:0000:0000:0000:1234:56FF:FE78:9ABC  120", // no zone: unusable
		"19:14:39.698  Rmv  40000002      14  Android_1P4E.local.  192.168.1.9  120",
		"19:14:39.698  Add  40000002      14  Android_1P4E.local.  127.0.0.1  120", // a phone can't send us to ourselves
	} {
		if ip, ok := parseAddr(l); ok {
			got = append(got, ip)
		}
	}
	var s []string
	for _, ip := range sortAddrs(got) {
		s = append(s, netip.AddrPortFrom(ip, 5555).String())
	}
	want := "[fe80::1234:56ff:fe78:9abc%en0]:5555 [2401:4900:1c5a::1]:5555 192.168.1.20:5555"
	if strings.Join(s, " ") != want {
		t.Errorf("got %v", s)
	}
}

func TestTXTValue(t *testing.T) {
	line := ` given_name=Ana\'s\ S25\ Ultra serial=R5CT v=2.0 api=37.0 name=SM-S938B`
	for key, want := range map[string]string{"given_name": "Ana's S25 Ultra", "serial": "R5CT", "name": "SM-S938B", "nope": ""} {
		if got := txtValue(line, key); got != want {
			t.Errorf("%s: got %q", key, got)
		}
	}
	if got := txtValue(`a=Jos\xC3\xA9 b=\\`, "a"); got != "José" {
		t.Errorf("hex: got %q", got)
	}
}

func TestSerialOf(t *testing.T) {
	for in, want := range map[string]string{
		"adb-R5CT10ABCDE-x1Y2z3": "R5CT10ABCDE",
		"adb-my-odd-serial-x1":   "my-odd-serial",
		"weird":                  "weird",
	} {
		if got := serialOf(in); got != want {
			t.Errorf("%s: got %s", in, got)
		}
	}
}

func TestClean(t *testing.T) {
	if got := clean("Pixel\x1b[2J\x07 8\u202e "); got != "Pixel[2J 8" {
		t.Errorf("got %q", got)
	}
	if got := clean(strings.Repeat("x", 100)); len([]rune(got)) != 40 {
		t.Errorf("not shortened: %q", got)
	}
}

func TestParseDevices(t *testing.T) {
	ts := parseDevices(`* daemon not running; starting now at tcp:5037
* daemon started successfully
List of devices attached
R5CT10XXXX             device usb:1-1 product:a model:SM_S938B device:b transport_id:1
emulator-5554          device product:sdk model:sdk_gphone64 transport_id:2
[fe80::1%en0]:37569    offline transport_id:3
192.168.1.4:5555       unauthorized transport_id:4
adb-R5CT-x1._adb-tls-connect._tcp device model:Pixel_8 transport_id:5
pixel.local:5555       device transport_id:6`)
	want := []struct {
		id           string
		online, wifi bool
	}{
		{"R5CT10XXXX", true, false}, {"emulator-5554", true, false}, {"[fe80::1%en0]:37569", false, true},
		{"192.168.1.4:5555", false, true}, {"adb-R5CT-x1._adb-tls-connect._tcp", true, true}, {"pixel.local:5555", true, true},
	}
	if len(ts) != len(want) {
		t.Fatalf("got %d devices", len(ts))
	}
	for i, w := range want {
		if ts[i].ID != w.id || ts[i].online() != w.online || ts[i].wifi() != w.wifi {
			t.Errorf("%d: %+v online=%v wifi=%v", i, ts[i], ts[i].online(), ts[i].wifi())
		}
	}
	if ts[0].Model != "SM-S938B" {
		t.Errorf("model %q", ts[0].Model)
	}
}

func TestClassifyConnect(t *testing.T) {
	for out, want := range map[string]error{
		"connected to [fe80::1%en0]:37569":                       nil,
		"already connected to 192.168.1.4:5555":                  nil,
		"failed to connect to 192.168.1.4:37569":                 errUnpaired,
		"failed to authenticate to 192.168.1.4:5555":             errUnpaired,
		"failed to connect to '192.168.1.4:1': No route to host": errServer,
	} {
		if got := classifyConnect(out); !errors.Is(got, want) || (want == nil && got != nil) {
			t.Errorf("%q: got %v", out, got)
		}
	}
}

func TestFind(t *testing.T) {
	ps := []phone{
		{Serial: "R5CT1", Name: "Ana's S25", Model: "SM-S938B"},
		{Serial: "R9ZX2", Name: "Ana's M36", Model: "SM-M366B"},
		{Serial: "X3", Name: "S25", Model: "copy"},
	}
	for q, want := range map[string]string{"m36": "R9ZX2", "R5CT": "R5CT1", "s25": "X3", "s938b": "R5CT1", "r9zx2": "R9ZX2"} {
		if p, err := find(ps, q); err != nil || p.Serial != want {
			t.Errorf("%q: got %v %v", q, p.Serial, err)
		}
	}
	for _, q := range []string{"ana", "nokia"} {
		if _, err := find(ps, q); err == nil {
			t.Errorf("%q: no error", q)
		}
	}
	for i, want := range []string{"r5ct1", "m36", "s25"} {
		if i == 0 {
			want = "sm-s938b" // "s25" is another phone's whole name
		}
		if got := shortName(ps[i], ps); got != want {
			t.Errorf("shortName(%s): got %q, want %q", ps[i].Name, got, want)
		}
	}
}

func TestTakePhoneFlag(t *testing.T) {
	for _, c := range []struct{ in, which, rest string }{
		{"-p s25 shell -p x", "s25", "shell -p x"},
		{"--phone=s25 logcat", "s25", "logcat"},
		{"shell pm list packages -p", "", "shell pm list packages -p"},
		{"", "", ""},
	} {
		which, rest, err := takePhoneFlag(strings.Fields(c.in))
		if err != nil || which != c.which || strings.Join(rest, " ") != c.rest {
			t.Errorf("%q: got %q %v %v", c.in, which, rest, err)
		}
	}
	if _, _, err := takePhoneFlag([]string{"-p"}); err == nil {
		t.Error("-p alone: no error")
	}
}

func TestIsCommand(t *testing.T) {
	root := newRoot()
	for in, want := range map[string]bool{
		"ls": true, "auto on": true, "pair": true, "pair 123456": true, "disconnect s25": true, "--help": true,
		"pair 10.0.0.2:4000 123456": false, "disconnect 10.0.0.2:5555": false, "shell": false, "install a.apk": false, "-d shell": false,
	} {
		if got := isCommand(root, strings.Fields(in)); got != want {
			t.Errorf("%q: got %v", in, got)
		}
	}
}

func TestQR(t *testing.T) {
	o := newQROffer()
	if strings.ContainsAny(o.Name+o.Secret, `;:,\"`) || len(o.Secret) < 10 {
		t.Errorf("offer %+v would need escaping or is weak", o)
	}
	if newQROffer() == o {
		t.Error("offers repeat")
	}
	if s, err := renderQR(o.Text()); err != nil || strings.Count(s, "\n") > 18 {
		t.Errorf("QR too tall or failed: %v", err)
	}
}

func TestBook(t *testing.T) {
	cfg = config{StateDir: filepath.Join(t.TempDir(), "state")}
	if err := remember(phone{Serial: "A", Name: "Zed", Addr: "10.0.0.2:1"}); err != nil {
		t.Fatal(err)
	}
	_ = remember(phone{Serial: "B", Name: "Ana"})
	_ = updateBook(func(b *book) { b.get("A").Held = true })
	_ = remember(phone{Serial: "A", Name: "Zed", Addr: "10.0.0.2:9"})
	b := loadBook()
	if len(b.Phones) != 2 || b.Phones[0].Name != "Ana" || b.get("A").Addr != "10.0.0.2:9" || b.get("A").Held {
		t.Errorf("got %+v", b.Phones)
	}
	if st, err := os.Stat(cfg.PhonesFile()); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v %v", st.Mode(), err)
	}
}

func TestLockExcludes(t *testing.T) {
	cfg = config{StateDir: t.TempDir()}
	unlock := lock("../../etc/x")
	got := make(chan struct{})
	go func() { lock("../../etc/x")(); close(got) }()
	select {
	case <-got:
		t.Fatal("two holders")
	case <-time.After(50 * time.Millisecond):
	}
	unlock()
	<-got
}

func TestAgentPlistEscapes(t *testing.T) {
	cfg = config{ADB: "/a&b/adb", StateDir: "/s"}
	if s := agentPlist("/x<y>/adbw"); !strings.Contains(s, "/x&lt;y&gt;/adbw") || !strings.Contains(s, "/a&amp;b/adb") {
		t.Error("not escaped")
	}
}
