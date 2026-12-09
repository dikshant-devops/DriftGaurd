// Package baseline persists a local, schema-versioned record of drift findings
// so DriftGuard can tell NEW drift from drift it has already seen — the state
// that turns a one-shot detector into a guard. A finding not in the baseline is
// "new"; one whose material values are unchanged is "known"; a user can "ack" a
// finding (stop it counting toward the drift signal until it materially changes)
// or "ignore" whole resources / attributes by rule.
//
// Storage is a single JSON file (.driftguard/state.json) behind Load/Save, so a
// shared/remote store can replace it later without changing callers. It holds
// NO secret values — only addresses, attribute names, and a value HASH.
package baseline

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path"
	"reflect"
	"sort"
	"time"

	"driftguard/internal/drift"
)

// SchemaVersion is the current on-disk state.json version.
const SchemaVersion = 1

// Status is a finding's classification against the baseline.
type Status string

const (
	StatusNew     Status = "new"     // not in the baseline (or materially re-drifted)
	StatusKnown   Status = "known"   // seen before, unchanged, not acknowledged
	StatusAcked   Status = "acked"   // user-acknowledged; does not count until it changes
	StatusIgnored Status = "ignored" // suppressed by an ignore rule
)

// Entry is one tracked finding's persisted state.
type Entry struct {
	Unit      string `json:"unit"`
	Address   string `json:"address"`
	Kind      string `json:"kind"`
	ValueHash string `json:"value_hash"`
	Acked     bool   `json:"acked,omitempty"`
	FirstSeen string `json:"first_seen"`
	LastSeen  string `json:"last_seen"`
}

// Rule suppresses matching drift. Address is a glob (path.Match) over the
// resource address; when Attr is set it is a glob over a drifted attribute name
// (suppressing only that attribute), otherwise the whole resource is ignored.
type Rule struct {
	Address string `json:"address"`
	Attr    string `json:"attr,omitempty"`
}

// State is the persisted baseline.
type State struct {
	Version int              `json:"version"`
	Entries map[string]Entry `json:"entries,omitempty"`
	Ignores []Rule           `json:"ignores,omitempty"`
}

// New returns an empty, current-version state.
func New() *State {
	return &State{Version: SchemaVersion, Entries: map[string]Entry{}}
}

// Classified is a finding annotated with its baseline status.
type Classified struct {
	Finding  drift.Finding
	Status   Status
	Material []string // drifted attributes that count (ignored ones removed)
}

func identityKey(f drift.Finding) string {
	return f.Unit + "|" + f.Address + "|" + string(f.Kind)
}

// driftedAttrs returns attribute keys whose value differs between Before and
// After. Kept local (mirrors resolve's logic) to avoid cross-package coupling.
func driftedAttrs(f drift.Finding) []string {
	keys := make(map[string]struct{}, len(f.Before)+len(f.After))
	for k := range f.Before {
		keys[k] = struct{}{}
	}
	for k := range f.After {
		keys[k] = struct{}{}
	}
	out := make([]string, 0, len(keys))
	for k := range keys {
		if !reflect.DeepEqual(f.After[k], f.Before[k]) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func (s *State) wholeResourceIgnored(address string) bool {
	for _, r := range s.Ignores {
		if r.Attr != "" {
			continue
		}
		if ok, _ := path.Match(r.Address, address); ok {
			return true
		}
	}
	return false
}

func (s *State) attrIgnored(address, attr string) bool {
	for _, r := range s.Ignores {
		if r.Attr == "" {
			continue
		}
		if ok, _ := path.Match(r.Address, address); !ok {
			continue
		}
		if ok, _ := path.Match(r.Attr, attr); ok {
			return true
		}
	}
	return false
}

// analyze computes a finding's identity key, value hash, and material (counting)
// drifted attributes. ignored is true when a whole-resource rule matched, or
// when the finding had attribute-level drift and every drifted attribute was
// ignored. Attribute-less kinds (replace/create/delete) are never ignored by an
// attribute rule — only by a whole-resource rule.
func (s *State) analyze(f drift.Finding) (key, hash string, material []string, ignored bool) {
	if s.wholeResourceIgnored(f.Address) {
		return "", "", nil, true
	}
	raw := driftedAttrs(f)
	for _, a := range raw {
		if !s.attrIgnored(f.Address, a) {
			material = append(material, a)
		}
	}
	if len(raw) > 0 && len(material) == 0 {
		return "", "", nil, true // all drift was in ignored attributes
	}
	return identityKey(f), valueHash(f, material), material, false
}

// valueHash is a stable digest of a finding's material drift: the material
// attributes' before/after values, plus the kind and replace paths (so an
// attribute-less change like a differing replace reason still re-surfaces).
// Only the hash is persisted — never the values themselves.
func valueHash(f drift.Finding, material []string) string {
	type pair struct {
		Attr   string `json:"attr"`
		Before any    `json:"before"`
		After  any    `json:"after"`
	}
	payload := struct {
		Kind    string   `json:"kind"`
		Pairs   []pair   `json:"pairs"`
		Replace []string `json:"replace,omitempty"`
	}{Kind: string(f.Kind), Replace: f.Replace}
	for _, a := range material { // material is already sorted
		payload.Pairs = append(payload.Pairs, pair{Attr: a, Before: f.Before[a], After: f.After[a]})
	}
	b, _ := json.Marshal(payload)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Classify annotates findings against the current state WITHOUT mutating it.
func (s *State) Classify(findings []drift.Finding) []Classified {
	out := make([]Classified, 0, len(findings))
	for _, f := range findings {
		key, hash, material, ignored := s.analyze(f)
		switch {
		case ignored:
			out = append(out, Classified{Finding: f, Status: StatusIgnored})
		default:
			e, ok := s.Entries[key]
			switch {
			case !ok, e.ValueHash != hash:
				// Unseen, or materially re-drifted since last recorded.
				out = append(out, Classified{Finding: f, Status: StatusNew, Material: material})
			case e.Acked:
				out = append(out, Classified{Finding: f, Status: StatusAcked, Material: material})
			default:
				out = append(out, Classified{Finding: f, Status: StatusKnown, Material: material})
			}
		}
	}
	return out
}

// Record folds findings into the state as the accepted baseline: new findings
// are inserted as known, and a finding whose material values changed updates the
// stored hash and clears a now-stale ack. now stamps first/last-seen (injected
// for testability). Ignored findings are not recorded.
func (s *State) Record(findings []drift.Finding, now time.Time) {
	if s.Entries == nil {
		s.Entries = map[string]Entry{}
	}
	ts := now.UTC().Format(time.RFC3339)
	for _, f := range findings {
		key, hash, _, ignored := s.analyze(f)
		if ignored {
			continue
		}
		e, ok := s.Entries[key]
		if !ok {
			s.Entries[key] = Entry{
				Unit: f.Unit, Address: f.Address, Kind: string(f.Kind),
				ValueHash: hash, FirstSeen: ts, LastSeen: ts,
			}
			continue
		}
		if e.ValueHash != hash {
			e.ValueHash = hash
			e.Acked = false // a material change invalidates a prior acknowledgement
		}
		e.LastSeen = ts
		s.Entries[key] = e
	}
}

// Ack marks every recorded entry for address (optionally scoped to unit) as
// acknowledged and returns the number updated. An acked entry stops counting as
// drift until its material values change.
func (s *State) Ack(unit, address string) int {
	n := 0
	for k, e := range s.Entries {
		if e.Address != address {
			continue
		}
		if unit != "" && e.Unit != unit {
			continue
		}
		if !e.Acked {
			e.Acked = true
			s.Entries[k] = e
		}
		n++
	}
	return n
}

// AddIgnore appends an ignore rule (deduped).
func (s *State) AddIgnore(r Rule) {
	for _, existing := range s.Ignores {
		if existing == r {
			return
		}
	}
	s.Ignores = append(s.Ignores, r)
}

// Actionable reports whether any classified finding should drive a non-zero
// drift exit code. Acked and ignored never count. With newOnly only NEW drift
// counts; otherwise NEW and KNOWN both count.
func Actionable(cs []Classified, newOnly bool) bool {
	for _, c := range cs {
		switch c.Status {
		case StatusNew:
			return true
		case StatusKnown:
			if !newOnly {
				return true
			}
		}
	}
	return false
}
