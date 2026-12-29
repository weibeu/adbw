package adbw

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// phone is a phone adbw has connected before.
type phone struct {
	Serial string    `json:"serial"`
	Name   string    `json:"name"`
	Model  string    `json:"model,omitempty"`
	Addr   string    `json:"addr,omitempty"` // where it last connected
	Seen   time.Time `json:"seen"`
	// Held: disconnected on purpose. The automatic mode leaves it alone until
	// the next adbw command connects it.
	Held bool `json:"held,omitempty"`
}

// book is the list of known phones.
type book struct {
	Default   string  `json:"default,omitempty"` // serial
	AskedAuto bool    `json:"asked_auto,omitempty"`
	Phones    []phone `json:"phones"`
}

func loadBook() book {
	var b book
	if data, err := os.ReadFile(cfg.PhonesFile()); err == nil {
		_ = json.Unmarshal(data, &b)
	}
	return b
}

// updateBook changes the list while no other adbw process can.
func updateBook(change func(*book)) error {
	defer lock("phones")()
	b := loadBook()
	change(&b)
	slices.SortStableFunc(b.Phones, func(x, y phone) int {
		return cmp.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name))
	})
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(cfg.PhonesFile(), append(data, '\n'), 0o600)
}

func (b *book) get(serial string) *phone {
	for i := range b.Phones {
		if b.Phones[i].Serial == serial {
			return &b.Phones[i]
		}
	}
	return nil
}

// remember records a phone that is connected now.
func remember(p phone) error {
	return updateBook(func(b *book) {
		p.Seen = time.Now().Truncate(time.Second)
		if old := b.get(p.Serial); old != nil {
			*old = p
			return
		}
		b.Phones = append(b.Phones, p)
	})
}

// matches reports whether q, typed by the user, means this phone.
func (p phone) matches(q string) bool {
	q = strings.ToLower(q)
	for _, s := range []string{p.Name, p.Model, p.Serial} {
		if strings.Contains(strings.ToLower(s), q) {
			return true
		}
	}
	return false
}

// find returns the one phone q means.
func find(phones []phone, q string) (phone, error) {
	var hits []phone
	for _, p := range phones {
		if strings.EqualFold(p.Serial, q) || strings.EqualFold(p.Name, q) {
			return p, nil
		}
		if p.matches(q) {
			hits = append(hits, p)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], nil
	case 0:
		if len(phones) == 0 {
			return phone{}, errors.New("no phones yet; connect one with adbw")
		}
		return phone{}, fmt.Errorf("no phone matches %q; you have %s", q, names(phones))
	}
	return phone{}, fmt.Errorf("%q matches %s; be more specific", q, names(hits))
}

func names(phones []phone) string {
	var s []string
	for _, p := range phones {
		s = append(s, p.Name)
	}
	return strings.Join(s, ", ")
}
