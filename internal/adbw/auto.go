package adbw

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

// The automatic mode is a launchd agent running `adbw auto run`. It sleeps
// until macOS reports a phone, and connects the phones adbw knows.

const agentLabel = "io.github.weibeu.adbw"

func agentFile() string { return filepath.Join(cfg.AgentsDir, agentLabel+".plist") }

func autoOn() bool {
	_, err := os.Stat(agentFile())
	return err == nil
}

func cmdAuto() *cobra.Command {
	c := &cobra.Command{
		Use:   "auto",
		Short: "Connect phones by itself",
		Long: `With auto on, phones you've connected before connect whenever their
wireless debugging is on. Runs in the background and starts at login.`,
		Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			if autoOn() {
				fmt.Println("on")
			} else {
				fmt.Println("off")
			}
			return nil
		},
	}
	c.AddCommand(
		&cobra.Command{Use: "on", Short: "Turn it on", Args: cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error {
				if err := needADB(); err != nil {
					return err
				}
				return setAuto(true)
			}},
		&cobra.Command{Use: "off", Short: "Turn it off", Args: cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error { return setAuto(false) }},
		&cobra.Command{Use: "run", Hidden: true, Args: cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error { return runAuto() }},
	)
	return c
}

func setAuto(on bool) error {
	target := fmt.Sprintf("gui/%d", os.Getuid())
	wasOn := autoOn()
	_, _ = launchctl("bootout", target+"/"+agentLabel) // fails when it isn't loaded
	if !on {
		if err := os.Remove(agentFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if wasOn {
			success("Automatic connections are off")
		} else {
			info("Automatic connections were already off")
		}
		return nil
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil { // for the log
		return err
	}
	if err := writeFileAtomic(agentFile(), []byte(agentPlist(self)), 0o644); err != nil {
		return err
	}
	var out string
	for range 10 { // bootout may still be finishing
		if out, err = launchctl("bootstrap", target, agentFile()); err == nil {
			success("Phones connect by themselves when wireless debugging is on")
			return nil
		}
		time.Sleep(300 * time.Millisecond)
	}
	_ = os.Remove(agentFile())
	return fmt.Errorf("launchd refused: %s", firstLine(out, err))
}

func launchctl(args ...string) (string, error) {
	out, err := exec.Command(cfg.Launchctl, args...).CombinedOutput()
	return string(out), err
}

// ProcessType is Interactive because the adb server inherits it: Background
// would leave every adb command on a throttled server.
func agentPlist(self string) string {
	esc := func(s string) string {
		var b strings.Builder
		_ = xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>` + agentLabel + `</string>
	<key>ProgramArguments</key>
	<array><string>` + esc(self) + `</string><string>auto</string><string>run</string></array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>ADBW_ADB</key><string>` + esc(cfg.ADB) + `</string>
		<key>ADBW_STATE_DIR</key><string>` + esc(cfg.StateDir) + `</string>
		<key>ANDROID_ADB_SERVER_PORT</key><string>` + esc(cfg.ServerPort) + `</string>
	</dict>
	<key>RunAtLoad</key><true/>
	<key>KeepAlive</key><true/>
	<key>ProcessType</key><string>Interactive</string>
	<key>AbandonProcessGroup</key><true/>
	<key>StandardErrorPath</key><string>` + esc(cfg.LogFile()) + `</string>
</dict>
</plist>
`
}

const recheckEvery = 30 * time.Second

func runAuto() error {
	if cfg.ADB == "" {
		return errors.New("adb isn't installed")
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if st, err := os.Stat(cfg.LogFile()); err == nil && st.Size() > 1<<20 {
		_ = os.Truncate(cfg.LogFile(), 0)
	}
	s := newSession(ctx, func(serial, _ string) bool {
		b := loadBook()
		p := b.get(serial)
		return p != nil && !p.Held
	})
	s.lazyServer = true
	defer s.wait()
	defer stop()
	s.start()
	log.Print("started")

	last := map[string]string{} // serial → last thing logged
	say := func(serial, what string) {
		if last[serial] != what {
			last[serial] = what
			log.Print(what)
		}
	}
	tick := time.NewTicker(recheckEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			s.recheck()
		case e := <-s.events:
			switch e.Kind {
			case evConnected:
				say(e.Serial, e.Name+" connected via "+e.Phone.Addr)
			case evUnpaired:
				say(e.Serial, e.Name+" isn't paired with this Mac anymore; run: adbw pair")
			case evUnreachable:
				say(e.Serial, e.Name+" doesn't answer")
			case evGone:
				delete(last, e.Serial)
			case evServer, evBlocked:
				say(e.Serial, e.Err.Error())
			}
			if e.Kind == evBlocked {
				// launchd starts it again; by then access may be allowed.
				time.Sleep(recheckEvery)
				return e.Err
			}
		}
	}
}
