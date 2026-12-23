package domain

import (
	"sort"
	"time"
)

// Policy 是什么时候说、什么时候再说。
type Policy struct {
	// Hold：一件事（或它变重、多了一个对象）要持续这么久才说，免得一晃而过的也叫人。
	Hold time.Duration
	// ClearAfter：不见了这么久才算过去；其间又出现，还是同一件事，不重新说。
	ClearAfter time.Duration
	// Repeat：「要处理」的一直没解决，隔这么久再说一次；0 是不再说。
	Repeat time.Duration
}

// Incident 是一件正在跟着的事。
type Incident struct {
	Item      Item      `json:"item"`
	FirstSeen time.Time `json:"first_seen"`
	// GoneSince：从什么时候起状态里没有它了；零值是还在。
	GoneSince time.Time `json:"gone_since,omitzero"`
	// WorseSince：从什么时候起它比说过的重（还没说过、级别升了、多了一个对象）；零值是没有。
	WorseSince time.Time `json:"worse_since,omitzero"`
	// LowerSince：从什么时候起它比说过的轻。轻了 ClearAfter 那么久，再升上去就要重新说。
	LowerSince time.Time `json:"lower_since,omitzero"`

	NotifiedAt       time.Time `json:"notified_at,omitzero"`
	NotifiedSeverity Severity  `json:"notified_severity,omitempty"`
	NotifiedParts    []string  `json:"notified_parts,omitempty"`
	// Owed：该说而还没有说成（发送失败）。它在说成之前就过去了，也要补一句，不能当作没发生。
	Owed bool `json:"owed,omitempty"`
}

// State 是告警程序自己记的：跟着哪些事、说过什么、今天的小结发了没有、发送失败了几次。重启之后接着用，不把说过的再说一遍。
type State struct {
	V         int                  `json:"v"`
	Incidents map[string]*Incident `json:"incidents"`
	// Blind：现在没有可信的状态（控制台没有在写）。其间不下结论：没有的不算过去，还在的不再催。
	Blind bool `json:"blind,omitempty"`

	// Greeted：第一次装上时的那一声报过了。
	Greeted   bool   `json:"greeted"`
	LastDaily string `json:"last_daily,omitempty"`
	// Raised、Cleared、Failures 是上一次小结以来的次数。
	Raised   int `json:"raised,omitempty"`
	Cleared  int `json:"cleared,omitempty"`
	Failures int `json:"failures,omitempty"`

	// FailedInARow 与 RetryAt：连着失败几次、下一次什么时候再试。LastSent 是上一次发送的时刻（成不成都算）。
	FailedInARow int       `json:"failed_in_a_row,omitempty"`
	RetryAt      time.Time `json:"retry_at,omitzero"`
	LastSent     time.Time `json:"last_sent,omitzero"`
}

// StateVersion 是状态的格式号。
const StateVersion = 1

// NewState 是一份空的状态。
func NewState() State { return State{V: StateVersion, Incidents: map[string]*Incident{}} }

// Change 是一次提醒说的是什么。
type Change string

const (
	ChangeNew   Change = "new"
	ChangeWorse Change = "worse"
	ChangeStill Change = "still"
	ChangeOver  Change = "over"
)

// Notice 是该说的一件事。
type Notice struct {
	Key    string
	Change Change
	Item   Item
	// Since 是它从什么时候开始；AtLeast 为真是只知道不晚于这时。Ended 只有过去了的才有。
	Since   time.Time
	AtLeast bool
	Ended   time.Time
	// Late：它发生时没能发出去，这是补的。
	Late bool
}

// Observe 记下此刻的「需要处理」。blind 为真时 items 只有告警程序自己的那一项（控制台没有在写），别的事原样放着。
func (s *State) Observe(items []Item, blind bool, now time.Time, p Policy) {
	s.Blind = blind
	here := map[string]bool{}
	for _, item := range items {
		key := item.Key()
		here[key] = true
		inc := s.Incidents[key]
		if inc == nil {
			inc = &Incident{FirstSeen: now}
			s.Incidents[key] = inc
		}
		inc.Item, inc.GoneSince = item, time.Time{}

		if inc.worse() {
			if inc.WorseSince.IsZero() {
				inc.WorseSince = now
			}
		} else {
			inc.WorseSince = time.Time{}
		}
		if !inc.NotifiedAt.IsZero() && item.Severity.rank() < inc.NotifiedSeverity.rank() {
			if inc.LowerSince.IsZero() {
				inc.LowerSince = now
			}
			if now.Sub(inc.LowerSince) >= p.ClearAfter {
				inc.NotifiedSeverity, inc.LowerSince = item.Severity, time.Time{}
			}
		} else {
			inc.LowerSince = time.Time{}
		}
	}
	for key, inc := range s.Incidents {
		if here[key] || (blind && inc.Item.Kind != KindConsoleSilent) {
			continue
		}
		if inc.GoneSince.IsZero() {
			inc.GoneSince = now
		}
		// 没说过、也不欠的，过去了就不用提。
		if now.Sub(inc.GoneSince) >= p.ClearAfter && inc.NotifiedAt.IsZero() && !inc.Owed {
			delete(s.Incidents, key)
		}
	}
}

func (i *Incident) worse() bool {
	if i.NotifiedAt.IsZero() || i.Item.Severity.rank() > i.NotifiedSeverity.rank() {
		return true
	}
	said := map[string]bool{}
	for _, part := range i.NotifiedParts {
		said[part] = true
	}
	for _, part := range i.Item.Parts() {
		if !said[part] {
			return true
		}
	}
	return false
}

// Due 给出此刻该说的，要处理的在前。它把该说的记成「欠着」，说成之后由 Confirm 勾掉。
func (s *State) Due(now time.Time, p Policy) []Notice {
	var out []Notice
	for key, inc := range s.Incidents {
		if s.Blind && inc.Item.Kind != KindConsoleSilent {
			continue
		}
		n := Notice{Key: key, Item: inc.Item, Since: inc.FirstSeen, AtLeast: inc.Item.SinceIsLowerBound}
		if at, err := time.Parse(time.RFC3339, inc.Item.Since); err == nil && at.Before(now) {
			n.Since = at
		}
		switch {
		case !inc.GoneSince.IsZero():
			if now.Sub(inc.GoneSince) < p.ClearAfter || (inc.NotifiedAt.IsZero() && !inc.Owed) {
				continue
			}
			n.Change, n.Ended, n.Late = ChangeOver, inc.GoneSince, inc.NotifiedAt.IsZero()
		case !inc.WorseSince.IsZero() && now.Sub(inc.WorseSince) >= p.Hold:
			n.Change = ChangeWorse
			if inc.NotifiedAt.IsZero() {
				n.Change = ChangeNew
			}
			inc.Owed = true
		case !inc.NotifiedAt.IsZero() && inc.Item.Severity == SeverityAction && p.Repeat > 0 && now.Sub(inc.NotifiedAt) >= p.Repeat:
			n.Change = ChangeStill
		default:
			continue
		}
		out = append(out, n)
	}
	sort.Slice(out, func(a, b int) bool {
		if x, y := out[a].order(), out[b].order(); x != y {
			return x < y
		}
		return out[a].Key < out[b].Key
	})
	return out
}

func (n Notice) order() int {
	switch {
	case (n.Change == ChangeNew || n.Change == ChangeWorse) && n.Item.Severity == SeverityAction:
		return 0
	case n.Change == ChangeStill:
		return 1
	case n.Change == ChangeOver:
		return 2
	}
	return 3
}

// Confirm 记下一件事说成了。
func (s *State) Confirm(n Notice, now time.Time) {
	inc := s.Incidents[n.Key]
	if inc == nil {
		return
	}
	if n.Change == ChangeOver {
		delete(s.Incidents, n.Key)
		s.Cleared++
		return
	}
	if inc.NotifiedAt.IsZero() {
		s.Raised++
	}
	inc.NotifiedAt, inc.NotifiedSeverity, inc.Owed = now, n.Item.Severity, false
	inc.WorseSince, inc.LowerSince = time.Time{}, time.Time{}
	// 说过的对象只增不减：同一件事里一个后端好了又坏，不重新说。
	said := map[string]bool{}
	for _, part := range append(inc.NotifiedParts, n.Item.Parts()...) {
		said[part] = true
	}
	inc.NotifiedParts = nil
	for part := range said {
		inc.NotifiedParts = append(inc.NotifiedParts, part)
	}
	sort.Strings(inc.NotifiedParts)
}

// Open 是说过而还没有过去的事，要处理的在前。
func (s *State) Open() []Item {
	var out []Item
	for _, inc := range s.Incidents {
		if inc.GoneSince.IsZero() && !inc.NotifiedAt.IsZero() {
			out = append(out, inc.Item)
		}
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Severity != out[b].Severity {
			return out[a].Severity == SeverityAction
		}
		return out[a].Key() < out[b].Key()
	})
	return out
}
