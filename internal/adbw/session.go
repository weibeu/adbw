package adbw

import (
	"context"
	"crypto/rand"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

// session finds phones and connects them, for as long as its context lives.
// A phone that isn't reachable or paired yet is tried again when it can be.
type session struct {
	ctx    context.Context
	want   func(serial, name string) bool // which phones to connect
	events chan event
	// lazyServer: start the adb server only once there is a phone to connect.
	lazyServer bool

	mu       sync.Mutex
	busy     int       // phones being worked on
	changed  time.Time // last time anything happened
	up       map[string]bool
	working  map[string]bool
	restarts int
	wg       sync.WaitGroup
}

type eventKind int

const (
	evConnected   eventKind = iota
	evUnpaired              // nearby, but this Mac isn't paired with it
	evUnreachable           // advertised, but doesn't answer
	evGone                  // stopped advertising
	evShowsCode             // its "pair with code" dialog is open
	evHidesCode
	evPairing
	evPaired
	evPairFailed
	evBlocked // macOS denies local network access
	evServer  // the adb server can't reach the network and is in use
)

type event struct {
	Kind   eventKind
	Serial string
	Name   string // empty when the phone doesn't say
	Inst   string
	Phone  phone // evConnected
	Err    error
}

func newSession(ctx context.Context, want func(serial, name string) bool) *session {
	if want == nil {
		want = func(string, string) bool { return true }
	}
	return &session{
		ctx: ctx, want: want, events: make(chan event, 64),
		changed: time.Now(), up: map[string]bool{}, working: map[string]bool{},
	}
}

func (s *session) emit(e event) {
	s.mu.Lock()
	s.changed = time.Now()
	s.mu.Unlock()
	select {
	case s.events <- e:
	case <-s.ctx.Done():
	}
}

// quiet reports whether nothing is in progress and nothing happened for d.
func (s *session) quiet(d time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.busy == 0 && time.Since(s.changed) >= d
}

func (s *session) spawn(fn func()) {
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		fn()
	}()
}

// wait returns once every goroutine is done; call it after ending ctx, before
// replacing this process.
func (s *session) wait() { s.wg.Wait() }

// start looks for phones that have wireless debugging on. The adb server
// must be up.
func (s *session) start() {
	// Phones that connected before are tried where they last were, too: it
	// works even when their advertisement is late.
	for _, p := range loadBook().Phones {
		at, err := netip.ParseAddrPort(p.Addr)
		if err != nil || !s.want(p.Serial, p.Name) {
			continue
		}
		s.begin()
		s.spawn(func() {
			defer s.end()
			if at, ok := dialFirst(s.ctx, []netip.Addr{at.Addr()}, int(at.Port()), 1500*time.Millisecond); ok {
				s.link(ad{Serial: p.Serial, Name: p.Name, Port: int(at.Port()), Addrs: []netip.Addr{at.Addr()}}, true)
			}
		})
	}
	s.spawn(func() {
		err := browse(s.ctx, connectService, func(inst string, up bool) {
			s.mu.Lock()
			s.up[inst] = up
			s.changed = time.Now()
			s.mu.Unlock()
			if up {
				s.spawn(func() { s.follow(inst) })
			} else {
				s.emit(event{Kind: evGone, Inst: inst, Serial: serialOf(inst)})
			}
		})
		if errors.Is(err, errBlocked) {
			s.emit(event{Kind: evBlocked, Err: err})
		}
	})
}

func (s *session) begin() { s.mu.Lock(); s.busy++; s.mu.Unlock() }
func (s *session) end() {
	s.mu.Lock()
	s.busy--
	s.changed = time.Now()
	s.mu.Unlock()
}

func (s *session) isUp(inst string) bool { s.mu.Lock(); defer s.mu.Unlock(); return s.up[inst] }

func (s *session) isWorking(inst string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.working[inst]
}

func (s *session) sleep(d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-s.ctx.Done():
		return false
	}
}

// follow connects an advertised phone, trying again while it is advertised
// but unreachable (asleep, or its address just changed).
func (s *session) follow(inst string) {
	s.mu.Lock()
	if s.working[inst] {
		s.mu.Unlock()
		return
	}
	s.working[inst] = true
	s.mu.Unlock()
	defer func() { s.mu.Lock(); delete(s.working, inst); s.mu.Unlock() }()

	for try := 0; ; try++ {
		if s.attempt(inst, try == 0) || !s.sleep(min(time.Duration(try+2)*time.Second, 15*time.Second)) || !s.isUp(inst) {
			return
		}
	}
}

// attempt reports whether there is nothing more to do for now.
func (s *session) attempt(inst string, first bool) bool {
	s.begin()
	defer s.end()
	a, err := resolve(s.ctx, inst, connectService)
	if s.ctx.Err() != nil {
		return true
	}
	if !s.want(a.Serial, s.nameOf(a)) {
		return true
	}
	if err == nil {
		err = s.link(a, false)
	}
	if errors.Is(err, errUnreachable) || err != nil && len(a.Addrs) == 0 {
		if first {
			s.emit(event{Kind: evUnreachable, Inst: inst, Serial: a.Serial, Name: s.nameOf(a)})
		}
		return false
	}
	return true
}

func (s *session) nameOf(a ad) string {
	if a.Name != "" {
		return a.Name
	}
	b := loadBook()
	if p := b.get(a.Serial); p != nil {
		return p.Name
	}
	return ""
}

// link connects one phone, unless it already is, and leaves it with exactly
// one Wi-Fi connection. With guess set the address is only where the phone
// used to be, so failing is not news.
func (s *session) link(a ad, guess bool) error {
	defer lock("phone-" + a.Serial)()
	if s.lazyServer {
		if _, err := ensureServer(); err != nil {
			return err
		}
	}
	if d, id, ok := existing(a.Serial); ok {
		s.connected(d, id)
		return nil
	}
	at, ok := dialFirst(s.ctx, a.Addrs, a.Port, 4*time.Second)
	if !ok {
		return errUnreachable
	}
	err := connect(at)
	b := loadBook()
	known := b.get(a.Serial) != nil
	if !guess && (errors.Is(err, errServer) || errors.Is(err, errUnpaired) && known) {
		// It answers this process but not the server. A server started by an
		// app without local network access behaves like this.
		if s.restart() {
			err = connect(at)
		}
	}
	if err == nil {
		d, alive := ask(at.String())
		switch {
		case !alive:
			err = errUnpaired
		case d.Serial != a.Serial && guess:
			err = errUnreachable // someone else has the address now
		default:
			s.connected(d, at.String())
			return nil
		}
		_, _ = adb(3*time.Second, "disconnect", at.String())
	}
	if guess {
		return err
	}
	kind := evUnpaired
	if errors.Is(err, errServer) {
		kind = evServer
	}
	s.emit(event{Kind: kind, Inst: a.Instance, Serial: a.Serial, Name: s.nameOf(a), Err: err})
	return err
}

// recheck connects phones that are advertised but dropped off adb, say after
// the Mac or the phone slept.
func (s *session) recheck() {
	var lost []string
	s.mu.Lock()
	for inst, up := range s.up {
		if up && !s.working[inst] {
			lost = append(lost, inst)
		}
	}
	s.mu.Unlock()
	lost = slices.DeleteFunc(lost, func(inst string) bool { return !s.want(serialOf(inst), "") })
	if len(lost) == 0 {
		return
	}
	ts, err := transports()
	b := loadBook()
	for _, inst := range lost {
		p := b.get(serialOf(inst))
		if err == nil && p != nil && slices.ContainsFunc(ts, func(t transport) bool { return t.online() && t.ID == p.Addr }) {
			continue
		}
		s.spawn(func() { s.follow(inst) })
	}
}

// restart replaces the adb server, at most once per session.
func (s *session) restart() bool {
	s.mu.Lock()
	s.restarts++
	first := s.restarts == 1
	s.mu.Unlock()
	if !first {
		return false
	}
	did, err := restartServer()
	return did && err == nil
}

func (s *session) connected(d details, id string) {
	p := phone{Serial: d.Serial, Name: d.Name, Model: d.Model, Addr: id}
	_ = remember(p)
	s.emit(event{Kind: evConnected, Serial: p.Serial, Name: p.Name, Phone: p})
}

// existing finds a working Wi-Fi connection to a phone and drops any others
// to the same phone.
func existing(serial string) (d details, id string, ok bool) {
	ts, err := transports()
	if err != nil {
		return d, "", false
	}
	b := loadBook()
	known := b.get(serial)
	var mine []transport
	for _, t := range ts {
		if !t.wifi() || t.emulator() {
			continue
		}
		switch {
		case t.mdns() && serialOf(strings.SplitN(t.ID, "._adb", 2)[0]) == serial,
			known != nil && known.Addr == t.ID:
			mine = append(mine, t)
		case t.online() && !t.mdns() && !knownAddr(b, t.ID): // connected by hand
			if d, ok := ask(t.ID); ok && d.Serial == serial {
				mine = append(mine, t)
			}
		}
	}
	// Prefer the connections made by address: they are the IPv6 ones.
	slices.SortStableFunc(mine, func(x, y transport) int {
		if x.mdns() == y.mdns() {
			return 0
		}
		if x.mdns() {
			return 1
		}
		return -1
	})
	for _, t := range mine {
		if !ok && t.online() {
			if got, alive := ask(t.ID); alive && got.Serial == serial {
				d, id, ok = got, t.ID, true
				continue
			}
		}
		_, _ = adb(3*time.Second, "disconnect", t.ID)
	}
	return d, id, ok
}

func knownAddr(b book, id string) bool {
	return slices.ContainsFunc(b.Phones, func(p phone) bool { return p.Addr == id })
}

// ---------------------------------------------------------------- pairing --

// qrOffer is what the QR code carries: the phone advertises a pairing service
// with this name and accepts this secret.
type qrOffer struct{ Name, Secret string }

func newQROffer() qrOffer { return qrOffer{"adbw-" + rand.Text()[:8], rand.Text()[:12]} }

// Text is the format Android's scanner expects.
func (o qrOffer) Text() string { return "WIFI:T:ADB;S:" + o.Name + ";P:" + o.Secret + ";;" }

// offer waits for phones to scan the QR code, and notices phones that show a
// pairing code instead.
func (s *session) offer(o qrOffer) {
	s.spawn(func() {
		_ = browse(s.ctx, pairingService, func(inst string, up bool) {
			switch {
			case inst == o.Name && up:
				s.spawn(func() { s.pairWith(inst, o.Secret) })
			case inst == o.Name:
			case up:
				s.spawn(func() {
					// Only for the phone's name; the code is asked for either way.
					a, _ := resolve(s.ctx, inst, connectService)
					s.emit(event{Kind: evShowsCode, Inst: inst, Serial: serialOf(inst), Name: s.nameOf(a)})
				})
			default:
				s.emit(event{Kind: evHidesCode, Inst: inst, Serial: serialOf(inst)})
			}
		})
	})
}

// pairWith pairs with the phone advertising inst, then connects it.
func (s *session) pairWith(inst, secret string) {
	s.begin()
	defer s.end()
	s.emit(event{Kind: evPairing, Inst: inst})
	guid, err := s.pairOnce(inst, secret)
	if err != nil {
		if s.ctx.Err() == nil {
			s.emit(event{Kind: evPairFailed, Inst: inst, Err: err})
		}
		return
	}
	s.emit(event{Kind: evPaired, Inst: guid, Serial: serialOf(guid)})
	if guid == "" {
		return // old phone; browsing finds it
	}
	s.mu.Lock()
	s.up[guid] = true
	s.mu.Unlock()
	for s.isWorking(guid) && s.sleep(100*time.Millisecond) { // an attempt from before pairing
	}
	s.follow(guid)
}

func (s *session) pairOnce(inst, secret string) (guid string, err error) {
	a, err := resolve(s.ctx, inst, pairingService)
	if err != nil {
		return "", err
	}
	at, ok := dialFirst(s.ctx, a.Addrs, a.Port, 4*time.Second)
	if !ok {
		return "", errUnreachable
	}
	return pair(at, secret)
}
