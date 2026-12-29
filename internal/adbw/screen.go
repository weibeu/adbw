package adbw

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// What `adbw` waits for: a moment for phones to turn up, then a QR code for
// as long as it takes.
const (
	searchFor = 2500 * time.Millisecond // before offering to pair
	settleFor = 500 * time.Millisecond  // after the last phone, for more
)

// outcome is what a search ended with.
type outcome struct {
	Connected []phone
	Unpaired  []event // nearby phones this Mac isn't paired with
	Paired    bool    // a phone was paired just now…
	NewSerial string  // …this one, if it said so
	Err       error
}

var errCancelled = errors.New("cancelled")

// tracker follows a session's events; the screen and the plain (no terminal)
// search share it.
type tracker struct {
	out         outcome
	unreachable map[string]event
	needPair    bool // only a newly paired phone will do
}

func (t *tracker) take(e event) {
	switch e.Kind {
	case evConnected:
		delete(t.unreachable, e.Serial)
		t.dropUnpaired(e.Serial)
		for i, p := range t.out.Connected {
			if p.Serial == e.Serial {
				t.out.Connected[i] = e.Phone
				return
			}
		}
		t.out.Connected = append(t.out.Connected, e.Phone)
	case evUnpaired:
		t.dropUnpaired(e.Serial)
		t.out.Unpaired = append(t.out.Unpaired, e)
	case evUnreachable:
		t.unreachable[e.Serial] = e
	case evGone:
		delete(t.unreachable, e.Serial)
		t.dropUnpaired(e.Serial)
	case evPaired:
		t.out.Paired, t.out.NewSerial = true, e.Serial
	case evBlocked, evServer:
		t.out.Err = e.Err
	}
}

func (t *tracker) dropUnpaired(serial string) {
	for i, u := range t.out.Unpaired {
		if u.Serial == serial {
			t.out.Unpaired = append(t.out.Unpaired[:i:i], t.out.Unpaired[i+1:]...)
			return
		}
	}
}

func (t *tracker) done(s *session) bool {
	return len(t.out.Connected) > 0 && (!t.needPair || t.out.Paired) && s.quiet(settleFor)
}

// untilKilled ends when adbw is told to stop, such as by its terminal window
// closing. Dying right away would leave dns-sd running for good.
func untilKilled() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), syscall.SIGHUP, syscall.SIGTERM)
}

// search finds and connects phones. In a terminal it shows what to do on the
// phone and waits; otherwise it gives up after a few seconds.
func search(want func(serial, name string) bool, needPair bool) outcome {
	if _, err := ensureServer(); err != nil {
		return outcome{Err: err}
	}
	ctx, cancel := untilKilled()
	s := newSession(ctx, want)
	defer s.wait()
	defer cancel()
	t := &tracker{unreachable: map[string]event{}, needPair: needPair}
	s.start()

	if !interactive() {
		deadline := time.After(searchFor + 2*time.Second)
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case e := <-s.events:
				t.take(e)
			case <-tick.C:
				if t.done(s) {
					return t.out
				}
			case <-deadline:
				return t.out
			case <-ctx.Done():
				t.out.Err = errCancelled
				return t.out
			}
		}
	}

	m := &screen{s: s, t: t, started: time.Now(), offering: needPair}
	if needPair {
		m.showQR()
	}
	_, err := tea.NewProgram(m, tea.WithOutput(os.Stderr), tea.WithContext(ctx)).Run()
	if m.cancelled || ctx.Err() != nil {
		t.out.Err = errCancelled
	} else if err != nil && t.out.Err == nil {
		t.out.Err = err
	}
	return t.out
}

// screen is the live view: a spinner, then the QR code and steps.
type screen struct {
	s             *session
	t             *tracker
	started       time.Time
	width, height int
	frame         int

	offering  bool
	qr        string
	showing   []event // phones showing a pairing code
	typed     string
	pairing   bool
	problem   string // why the last try failed
	finished  bool
	cancelled bool
}

type (
	tickMsg  struct{}
	eventMsg event
)

func (m *screen) Init() tea.Cmd { return tea.Batch(tick(), m.next()) }

func tick() tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m *screen) next() tea.Cmd {
	return func() tea.Msg {
		select {
		case e := <-m.s.events:
			return eventMsg(e)
		case <-m.s.ctx.Done():
			return nil
		}
	}
}

func (m *screen) showQR() {
	o := newQROffer()
	m.offering = true
	m.qr, _ = renderQR(o.Text())
	m.s.offer(o)
}

func (m *screen) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.KeyPressMsg:
		return m, m.key(msg)
	case eventMsg:
		m.take(event(msg))
		return m, m.next()
	case tickMsg:
		m.frame++
		if m.t.done(m.s) || m.t.out.Err != nil && len(m.t.out.Connected) == 0 {
			m.finished = true
			return m, tea.Quit
		}
		if !m.offering && len(m.t.out.Connected) == 0 && time.Since(m.started) > searchFor {
			m.showQR()
		}
		return m, tick()
	}
	return m, nil
}

func (m *screen) take(e event) {
	m.t.take(e)
	switch e.Kind {
	case evShowsCode:
		m.hide(e.Inst)
		m.showing = append(m.showing, e)
	case evHidesCode:
		m.hide(e.Inst)
	case evPairing:
		m.pairing, m.problem = true, ""
	case evPaired:
		m.pairing = false
	case evPairFailed:
		m.pairing = false
		m.typed = ""
		m.problem = pairProblem(e.Err)
	}
}

func (m *screen) hide(inst string) {
	for i, e := range m.showing {
		if e.Inst == inst {
			m.showing = append(m.showing[:i:i], m.showing[i+1:]...)
			break
		}
	}
	if len(m.showing) == 0 {
		m.typed = ""
	}
}

func pairProblem(err error) string {
	if strings.Contains(strings.ToLower(err.Error()), "wrong password") {
		return "That code didn't match."
	}
	return "Pairing failed: " + strings.TrimPrefix(err.Error(), "Failed: ")
}

func (m *screen) key(k tea.KeyPressMsg) tea.Cmd {
	switch s := k.String(); {
	case s == "ctrl+c", s == "esc", s == "q":
		m.cancelled, m.finished = true, true
		return tea.Quit
	case len(m.showing) == 0 || m.pairing:
	case s == "backspace" && m.typed != "":
		m.typed = m.typed[:len(m.typed)-1]
	case len(s) == 1 && s[0] >= '0' && s[0] <= '9' && len(m.typed) < 6:
		m.typed += s
		if len(m.typed) == 6 {
			// One phone at a time shows a code in practice; the latest wins.
			inst, secret := m.showing[len(m.showing)-1].Inst, m.typed
			m.s.spawn(func() { m.s.pairWith(inst, secret) })
			m.pairing = true
		}
	}
	return nil
}

var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

func (m *screen) View() tea.View {
	if m.finished || m.width == 0 {
		return tea.NewView("")
	}
	spin := stCyan.Render(spinnerFrames[m.frame%len(spinnerFrames)]) + " "
	if !m.offering {
		return tea.NewView(spin + "Looking for phones…\n")
	}

	qrWidth := lipgloss.Width(m.qr)
	beside := m.width >= qrWidth+3+44
	textWidth := min(m.width-2, 60)
	if beside {
		textWidth = min(m.width-qrWidth-3, 56)
	}
	text := m.steps(spin, textWidth)
	need := lipgloss.Height(m.qr) + 1
	var body string
	switch {
	case beside && m.height > need:
		body = lipgloss.JoinHorizontal(lipgloss.Center, m.qr, "   ", text)
	case !beside && m.height > need+lipgloss.Height(text)+1:
		body = m.qr + "\n\n" + text
	default:
		body = text + "\n\n" + stYellow.Render("Make this window bigger to see the QR code.")
	}
	return tea.NewView("\n" + body + "\n")
}

func (m *screen) steps(spin string, width int) string {
	var b strings.Builder
	wrap := lipgloss.NewStyle().Width(width)
	p := func(format string, a ...any) { b.WriteString(wrap.Render(fmt.Sprintf(format, a...)) + "\n") }
	step := func(n, s string) {
		b.WriteString(lipgloss.JoinHorizontal(lipgloss.Top, n+" ", wrap.Width(width-3).Render(s)) + "\n")
	}

	p("%s", bold("On the phone"))
	step("1.", "Settings → Developer options → Wireless debugging: turn it on.")
	step("2.", "First time with this Mac? Open it, tap "+bold("Pair device with QR code")+" and scan this.")
	p("")
	p("%s", stDim.Render("Phones you've paired connect at step 1."))
	p("%s", stDim.Render("No Developer options? In Settings → About phone, tap Build number 7 times."))
	p("")

	if m.problem != "" {
		p("%s %s", stYellow.Render("!"), m.problem)
	}
	switch {
	case m.pairing:
		p("%sPairing…", spin)
	case m.t.out.Paired:
		p("%sPaired. Connecting…", spin)
	case len(m.showing) > 0:
		who := m.showing[len(m.showing)-1].Name
		if who == "" {
			who = "A phone"
		}
		p("%s is showing a pairing code.", bold(who))
		p("Type it here: %s", stCyan.Render(m.typed+strings.Repeat("_", 6-len(m.typed))))
	default:
		p("%s%s", spin, m.waitingFor())
	}
	return strings.TrimRight(b.String(), "\n")
}

func (m *screen) waitingFor() string {
	for _, e := range m.t.unreachable {
		if e.Name != "" {
			return e.Name + " doesn't answer. Unlock it; same Wi-Fi?"
		}
	}
	var near []string
	for _, e := range m.t.out.Unpaired {
		if e.Name != "" {
			near = append(near, e.Name)
		}
	}
	if len(near) == 1 {
		return near[0] + " is nearby but not paired. Scan to pair."
	}
	return "Waiting for a phone…"
}
