package adbw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"charm.land/fang/v2"
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/spf13/cobra"
)

// Main runs adbw and returns the exit code. Anything that is not an adbw
// command goes to adb: `adbw install app.apk` is `adb install app.apk` on the
// phone you mean, connected first if it isn't.
func Main(args []string, version string) int {
	loadConfig()
	which, args, err := takePhoneFlag(args)
	if err == nil {
		root := newRoot()
		switch {
		case len(args) == 0:
			err = connectPhones(which)
		case isCommand(root, args) && which != "":
			err = fmt.Errorf("-p goes with adb commands; try: adbw %s %s", args[0], which)
		case isCommand(root, args):
			root.SetArgs(args)
			if fang.Execute(context.Background(), root, fang.WithVersion(version), fang.WithoutManpage()) != nil {
				return 1
			}
			return 0
		default:
			err = passthrough(which, args)
		}
	}
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errCancelled), errors.Is(err, huh.ErrUserAborted):
		return 130
	}
	report(err)
	return 1
}

// report prints an error, and what to do about the ones with a known cure.
func report(err error) {
	note(stRed.Render("✗"), "%s", err)
	switch {
	case errors.Is(err, errBlocked), errors.Is(err, errServer):
		hint("Allow your terminal in System Settings → Privacy & Security → Local Network,")
		hint("then run: adb kill-server")
	case errors.Is(err, errNothing):
		hint("Turn on Wireless debugging on the phone (Settings → Developer options).")
		hint("First time with this Mac? Run adbw in a terminal to pair it.")
	}
}

// takePhoneFlag takes a leading -p <phone> off the arguments.
func takePhoneFlag(args []string) (which string, rest []string, err error) {
	if len(args) == 0 {
		return "", args, nil
	}
	if v, ok := strings.CutPrefix(args[0], "--phone="); ok && v != "" {
		return v, args[1:], nil
	}
	if args[0] == "-p" || args[0] == "--phone" {
		if len(args) < 2 || args[1] == "" {
			return "", nil, errors.New("-p needs a phone: part of its name, model or serial")
		}
		return args[1], args[2:], nil
	}
	return "", args, nil
}

// isCommand reports whether args are for adbw rather than adb. adb has pair
// and disconnect too; with an address they are adb's.
func isCommand(root *cobra.Command, args []string) bool {
	switch args[0] {
	case "help", "-h", "--help", "-v", "--version", cobra.ShellCompRequestCmd, cobra.ShellCompNoDescRequestCmd, "completion":
		return true
	case "pair", "disconnect":
		return len(args) < 2 || !strings.Contains(args[1], ":") && !strings.Contains(args[1], "._adb")
	}
	return slices.ContainsFunc(root.Commands(), func(c *cobra.Command) bool {
		return c.Name() == args[0] || slices.Contains(c.Aliases, args[0])
	})
}

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:   "adbw [-p phone] [adb command]",
		Short: "Connect Android phones to adb over Wi-Fi",
		Long: `Connects your phones to adb over Wi-Fi. If there is nothing to connect it
shows a QR code to pair one.

Anything that isn't an adbw command goes to adb, on the phone you mean,
connected first if needed.`,
		Example: `# Connect, or pair a new phone
adbw

# Any adb command
adbw install app.apk

# With several phones: part of a name, model or serial
adbw -p pixel shell

# Connect by itself from now on
adbw auto on`,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddCommand(cmdPair(), cmdLs(), cmdUse(), cmdDisconnect(), cmdForget(), cmdAuto())
	return root
}

func phoneArgs(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var out []string
	for _, p := range loadBook().Phones {
		out = append(out, p.Name)
	}
	return out, cobra.ShellCompDirectiveNoFileComp
}

// needADB makes sure adb is installed, offering to install it.
func needADB() error {
	if cfg.ADB != "" {
		return nil
	}
	brew, err := exec.LookPath("brew")
	if err != nil {
		for _, p := range []string{"/opt/homebrew/bin/brew", "/usr/local/bin/brew"} {
			if _, serr := os.Stat(p); serr == nil {
				brew, err = p, nil
				break
			}
		}
	}
	if err == nil && interactive() {
		yes, cerr := confirm("adb isn't installed. Install it with Homebrew?", "Runs: brew install --cask android-platform-tools")
		if cerr != nil {
			return cerr
		}
		if yes {
			c := exec.Command(brew, "install", "--cask", "android-platform-tools")
			c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stderr, os.Stderr
			if err := c.Run(); err != nil {
				return fmt.Errorf("installing adb: %w", err)
			}
			loadConfig()
			if cfg.ADB != "" {
				return nil
			}
		}
	}
	return errors.New("adb isn't installed; get it with: brew install --cask android-platform-tools")
}

func confirm(title, about string) (bool, error) {
	yes := true
	f := huh.NewConfirm().Title(title).Value(&yes)
	if about != "" {
		f = f.Description(about)
	}
	err := huh.NewForm(huh.NewGroup(f)).WithOutput(os.Stderr).WithShowHelp(false).Run()
	return yes, err
}

// ---------------------------------------------------------------- connect --

var errNothing = errors.New("no phone found")

// wanted turns what the user typed after -p into a filter. A phone adbw
// knows is matched by its serial alone, so "pixel" can't mean a stranger's.
func wanted(which string) (func(serial, name string) bool, error) {
	if which == "" {
		return nil, nil
	}
	phones := loadBook().Phones
	known, err := find(phones, which)
	if err == nil {
		return func(serial, _ string) bool { return serial == known.Serial }, nil
	}
	if len(phones) > 0 {
		return nil, err
	}
	return func(serial, name string) bool { return phone{Serial: serial, Name: name}.matches(which) }, nil
}

func connectPhones(which string) error {
	if err := needADB(); err != nil {
		return err
	}
	want, err := wanted(which)
	if err != nil {
		return err
	}
	return show(search(want, false))
}

// show prints what a search found, and offers the one-time settings after
// pairing.
func show(out outcome) error {
	for _, p := range out.Connected {
		success("%s connected", bold(p.Name))
	}
	if len(out.Connected) == 0 {
		switch {
		case out.Err != nil:
			return out.Err
		case len(out.Unpaired) > 0:
			return fmt.Errorf("%s nearby, not paired with this Mac: %w", plural(len(out.Unpaired), "phone"), errNothing)
		}
		return errNothing
	}
	if errors.Is(out.Err, errCancelled) {
		return out.Err
	}
	if out.Paired && interactive() {
		if err := afterPairing(out.Connected, out.NewSerial); err != nil {
			return err
		}
	}
	if n := len(out.Connected); n > 1 && loadBook().Default == "" {
		hint("Choose one with -p: adbw -p %s shell", shortName(out.Connected[n-1], out.Connected))
	}
	return nil
}

// shortName is a word to type for a phone, that only it matches.
func shortName(p phone, among []phone) string {
	for _, w := range append(strings.Fields(p.Name), p.Model, p.Serial) {
		w = strings.ToLower(w)
		if strings.ContainsAny(w, `'"’&;|$()<>*`) || len(w) < 2 {
			continue
		}
		if q, err := find(among, w); err == nil && q.Serial == p.Serial {
			return w
		}
	}
	return p.Serial
}

// afterPairing offers, once, the two settings that make pairing a one-time
// thing.
func afterPairing(phones []phone, serial string) error {
	for _, p := range phones {
		if serial != "" && p.Serial != serial {
			continue
		}
		if d, ok := ask(p.Addr); ok && !d.KeepsPairings {
			yes, err := confirm("Keep "+p.Name+" paired for good?", "Otherwise Android forgets this Mac after 7 days without use.")
			if err != nil {
				return err
			}
			if yes {
				if out, err := adb(5*time.Second, "-s", p.Addr, "shell", "settings put global adb_allowed_connection_time 0"); err != nil || out != "" {
					warn("The phone refused: %s", firstLine(out, err))
				} else {
					success("%s stays paired", bold(p.Name))
				}
			}
		}
	}
	if b := loadBook(); b.AskedAuto || autoOn() {
		return nil
	}
	yes, err := confirm("Connect by itself from now on?", "Whenever wireless debugging is on. Turn off with: adbw auto off")
	if err != nil {
		return err
	}
	_ = updateBook(func(b *book) { b.AskedAuto = true })
	if yes {
		return setAuto(true)
	}
	return nil
}

func cmdPair() *cobra.Command {
	return &cobra.Command{
		Use:   "pair [code]",
		Short: "Pair a new phone",
		Long: `Shows a QR code to scan with the phone: Developer options → Wireless
debugging → Pair device with QR code.

Or pass the 6-digit code from "Pair device with pairing code".`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if err := needADB(); err != nil {
				return err
			}
			if len(args) == 1 {
				return quietly(pairByCode(args[0]))
			}
			if !interactive() {
				return errors.New("the QR code needs a terminal; or pass the phone's 6-digit code")
			}
			return quietly(show(search(nil, true)))
		},
	}
}

// quietly drops the error of a prompt the user backed out of.
func quietly(err error) error {
	if errors.Is(err, errCancelled) || errors.Is(err, huh.ErrUserAborted) {
		return nil
	}
	return err
}

func pairByCode(secret string) error {
	if len(secret) != 6 || strings.Trim(secret, "0123456789") != "" {
		return errors.New("the code is 6 digits")
	}
	if _, err := ensureServer(); err != nil {
		return err
	}
	kctx, kcancel := untilKilled()
	defer kcancel()
	ctx, cancel := context.WithTimeout(kctx, 30*time.Second)
	defer cancel()
	inst := ""
	bctx, stop := context.WithCancel(ctx)
	defer stop()
	if err := browse(bctx, pairingService, func(i string, up bool) {
		if up && inst == "" {
			inst = i
			stop()
		}
	}); err != nil {
		return err
	}
	if inst == "" {
		return errors.New("no phone is showing a pairing code; open Wireless debugging → Pair device with pairing code")
	}
	s := newSession(ctx, nil)
	defer s.wait()
	defer cancel()
	t := &tracker{unreachable: map[string]event{}, needPair: true}
	s.spawn(func() { s.pairWith(inst, secret) })
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case e := <-s.events:
			t.take(e)
			if e.Kind == evPairFailed {
				return errors.New(pairProblem(e.Err))
			}
		case <-tick.C:
			if t.done(s) {
				return show(t.out)
			}
		case <-ctx.Done():
			return show(t.out)
		}
	}
}

// -------------------------------------------------------------------- adb --

// noPhone are adb commands that aren't about one device.
var noPhone = []string{
	"devices", "help", "version", "start-server", "kill-server", "server-status", "connect", "pair",
	"disconnect", "mdns", "keygen", "host-features", "nodaemon",
}

// passthrough runs an adb command on the phone the user means. It replaces
// this process, so signals, exit codes and terminals work as with adb itself.
func passthrough(which string, args []string) error {
	if err := needADB(); err != nil {
		return err
	}
	if which == "" && (strings.HasPrefix(args[0], "-") || slices.Contains(noPhone, args[0])) {
		return execADB(args)
	}
	id, err := pickPhone(which)
	if err != nil {
		return err
	}
	return execADB(append([]string{"-s", id}, args...))
}

func cmdLs() *cobra.Command {
	var asJSON bool
	c := &cobra.Command{
		Use:     "ls",
		Aliases: []string{"list"},
		Short:   "Your phones and whether they are connected",
		Args:    cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			if err := needADB(); err != nil {
				return err
			}
			rows, strangers, err := gatherRows()
			if err != nil {
				return err
			}
			if asJSON {
				data, err := json.MarshalIndent(rows, "", "  ")
				if err != nil {
					return err
				}
				fmt.Println(string(data))
				return nil
			}
			if len(rows) > 0 {
				lipgloss.Println(renderLs(rows, time.Now()))
			} else {
				info("No phones yet. Connect one with %s", code("adbw"))
			}
			if strangers > 0 {
				hint("%s nearby that this Mac doesn't know. To pair: adbw pair", plural(strangers, "phone"))
			}
			return nil
		},
	}
	c.Flags().BoolVar(&asJSON, "json", false, "machine-readable output")
	return c
}

func cmdUse() *cobra.Command {
	var none bool
	c := &cobra.Command{
		Use:               "use [phone]",
		Short:             "Choose the phone adbw commands go to",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: phoneArgs,
		RunE: func(_ *cobra.Command, args []string) error {
			b := loadBook()
			switch {
			case none:
				if err := updateBook(func(b *book) { b.Default = "" }); err != nil {
					return err
				}
				success("No default phone")
			case len(args) == 0:
				p := b.get(b.Default)
				if p == nil {
					info("No default phone. Set one with %s", code("adbw use <phone>"))
					return nil
				}
				fmt.Println(p.Name)
			default:
				p, err := find(b.Phones, args[0])
				if err != nil {
					return err
				}
				if err := updateBook(func(b *book) { b.Default = p.Serial }); err != nil {
					return err
				}
				success("adbw commands go to %s", bold(p.Name))
			}
			return nil
		},
	}
	c.Flags().BoolVar(&none, "none", false, "go back to asking")
	return c
}

func cmdDisconnect() *cobra.Command {
	return &cobra.Command{
		Use:               "disconnect [phone]",
		Short:             "Disconnect a phone, or all of them",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: phoneArgs,
		RunE: func(_ *cobra.Command, args []string) error {
			if err := needADB(); err != nil {
				return err
			}
			ds, err := devices()
			if err != nil {
				return err
			}
			ds = slices.DeleteFunc(ds, func(d device) bool { return d.Via != viaWiFi })
			if len(args) == 1 {
				p, err := find(loadBook().Phones, args[0])
				if err != nil {
					return err
				}
				ds = slices.DeleteFunc(ds, func(d device) bool { return d.Serial != p.Serial })
				if len(ds) == 0 {
					info("%s isn't connected", bold(p.Name))
					return nil
				}
			}
			if len(ds) == 0 {
				info("Nothing connected over Wi-Fi")
				return nil
			}
			for _, d := range ds {
				// Held first, or the automatic mode could reconnect it.
				_ = updateBook(func(b *book) {
					if p := b.get(d.Serial); p != nil {
						p.Held = true
					}
				})
				if out, err := adb(5*time.Second, "disconnect", d.ID); err != nil {
					return errors.New(firstLine(out, err))
				}
				success("%s disconnected", bold(d.Name))
			}
			return nil
		},
	}
}

func cmdForget() *cobra.Command {
	return &cobra.Command{
		Use:               "forget <phone>",
		Short:             "Take a phone off the list",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: phoneArgs,
		RunE: func(_ *cobra.Command, args []string) error {
			p, err := find(loadBook().Phones, args[0])
			if err != nil {
				return err
			}
			if err := updateBook(func(b *book) {
				b.Phones = slices.DeleteFunc(b.Phones, func(q phone) bool { return q.Serial == p.Serial })
				if b.Default == p.Serial {
					b.Default = ""
				}
			}); err != nil {
				return err
			}
			success("%s forgotten", bold(p.Name))
			hint("It still trusts this Mac: remove it on the phone under Wireless debugging → Paired devices.")
			return nil
		},
	}
}
