package rooms

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hive-controls/ops-kit/cockpitapi"
)

// TestAsksRandomStateMachine plays random stories of asks in rooms with a lead
// (contract 1.7, rules A to E) and checks the rules after every step. A story is
// a list of random steps (asks, the lead's answers, forwards, mentions, passes,
// the owner's answers and dismissals, mutes, lead changes, seat deletions and
// removals, budget, pause, forced turns, relay claims and results, a moved
// clock) over three rooms that share three t3 and three poll seats. After each
// step it reads every room as the owner does (detail and transcript) and
// checks:
//
//   - an open ask is either with the room's lead, which is not muted, while a
//     turn runs in the room or one was queued there less than 20 minutes
//     (turnExpiry) ago; or exactly one prompt of the owner; or, with an open
//     forward, no prompt itself;
//   - once the owner's, an ask stays the owner's;
//   - an answered asker has a turn queued or running, unless the room is paused,
//     the asker is muted or gone, or the owner sees a budget prompt;
//   - an ask is answered only by the owner mentioning its asker (or the author of
//     its forward), or by a post of the lead it is with, mentioning its asker,
//     while it has no open forward. A lead's post never answers an ask of the
//     owner, nor a forward.
//
// The clock moves by a minute, by just under and just over 20 minutes, and by
// just over 24 hours (idleLimit).
//
// A failing seed is shrunk to the shortest story that breaks the same rule, and
// printed. ASKS_SEEDS sets the number of seeds and ASKS_STEPS the steps per
// story; the default run is short, -short shorter.

type rStep struct {
	kind    int
	a, b, c int // choices, taken modulo what exists when the step runs
}

const (
	rRead = iota
	rAsk
	rLeadAnswer
	rForward
	rForwardNaming
	rPlain
	rMention
	rPass
	rOwnerSend
	rOwnerSendLead
	rDismiss
	rMute
	rSetLead
	rDelete
	rRemove
	rAdd
	rLeave
	rBudget
	rPause
	rForce
	rClaim
	rDone
	rClock
	rKinds
)

var rWeights = [rKinds]int{rRead: 10, rAsk: 12, rLeadAnswer: 8, rForward: 6, rForwardNaming: 3, rPlain: 5, rMention: 5, rPass: 5,
	rOwnerSend: 4, rOwnerSendLead: 3, rDismiss: 2, rMute: 3, rSetLead: 3, rDelete: 1, rRemove: 1, rAdd: 2, rLeave: 1, rBudget: 2,
	rPause: 2, rForce: 2, rClaim: 5, rDone: 5, rClock: 5}

func genStory(seed uint64, n int) []rStep {
	r := rand.New(rand.NewPCG(seed, 17))
	total := 0
	for _, w := range rWeights {
		total += w
	}
	out := make([]rStep, n)
	for i := range out {
		x, k := r.IntN(total), 0
		for x >= rWeights[k] {
			x -= rWeights[k]
			k++
		}
		out[i] = rStep{kind: k, a: r.IntN(1000), b: r.IntN(1000), c: r.IntN(1000)}
	}
	return out
}

// violation is a broken rule: rule names the rule (the shrinker keeps it), msg the detail.
type violation struct{ rule, msg string }

type askRun struct {
	e       *env
	rooms   []string
	seats   []string
	deleted map[string]bool
	handed  []int64 // relay turns handed out and not reported
	story   []string
	// what the last check saw, per room
	open      map[string]map[int]cockpitapi.RoomMessageRecord
	ownerHeld map[string]map[int]bool // seen as the owner's
	lastLead  map[string]string
}

func (r *askRun) pick(xs []string, i int) string {
	if len(xs) == 0 {
		return ""
	}
	return xs[i%len(xs)]
}

func (r *askRun) live() []string {
	var out []string
	for _, s := range r.seats {
		if !r.deleted[s] {
			out = append(out, s)
		}
	}
	return out
}

func (r *askRun) openSeqs(room string, forwards bool) []int {
	var out []int
	for q, m := range r.open[room] {
		if (m.Forward != 0) == forwards {
			out = append(out, q)
		}
	}
	slices.Sort(out)
	return out
}

func (r *askRun) owner(action string, req ownerReq) int {
	return r.e.owner(action, req).Code
}

func (r *askRun) postText(seat, room, text string, fwd int) int {
	return r.e.post(r.e.tokA, cockpitapi.RouteRoomsPost, cockpitapi.PostRoomRequest{RoomTarget: target(room, seat), ID: r.e.uniq("p"), Text: text, Doing: "x", Forward: fwd}).Code
}

func (r *askRun) read(seat, room string) int {
	return r.e.post(r.e.tokA, cockpitapi.RouteRoomsRead, cockpitapi.ReadRoomRequest{RoomTarget: target(room, seat)}).Code
}

// answers is what a step may answer: the asker handles the owner or the lead
// mentioned, and who mentioned them.
type answers struct {
	byOwner bool
	byLead  string
	targets []string
}

func (r *askRun) step(s rStep) (answers, int) {
	e, room := r.e, r.pick(r.rooms, s.a)
	seats := r.live()
	seat, other := r.pick(seats, s.b), r.pick(seats, s.c)
	lead := r.lastLead[room]
	say := func(f string, args ...any) { r.story = append(r.story, fmt.Sprintf(f, args...)) }
	ri := strconv.Itoa(slices.Index(r.rooms, room))
	switch s.kind {
	case rRead:
		say("@%s reads room %s", seat, ri)
		return answers{}, r.read(seat, room)
	case rAsk:
		say("@%s reads and asks the owner in room %s", seat, ri)
		r.read(seat, room)
		return answers{}, r.postText(seat, room, "@owner may I go on?", 0)
	case rLeadAnswer:
		if lead == "" {
			return answers{}, 0
		}
		say("the lead @%s reads and answers @%s in room %s", lead, other, ri)
		r.read(lead, room)
		return answers{byLead: lead, targets: []string{other}}, r.postText(lead, room, "@"+other+" yes, go on", 0)
	case rForward, rForwardNaming:
		qs := r.openSeqs(room, false)
		if lead == "" || len(qs) == 0 {
			return answers{}, 0
		}
		q := qs[s.b%len(qs)]
		text := "@owner passing this on"
		if s.kind == rForwardNaming {
			text = "@owner passing on what @" + r.open[room][q].Author + " asks"
		}
		say("the lead @%s forwards #%d in room %s (%q)", lead, q, ri, text)
		r.read(lead, room)
		return answers{}, r.postText(lead, room, text, q)
	case rPlain:
		say("@%s posts a plain line in room %s", seat, ri)
		return answers{}, r.postText(seat, room, "working on it", 0)
	case rMention:
		say("@%s mentions @%s in room %s", seat, other, ri)
		a := answers{}
		if seat == lead {
			a = answers{byLead: lead, targets: []string{other}}
		}
		return a, r.postText(seat, room, "@"+other+" please check", 0)
	case rPass:
		say("@%s passes in room %s", seat, ri)
		return answers{}, e.post(e.tokA, cockpitapi.RouteRoomsPass, target(room, seat)).Code
	case rOwnerSend:
		var ts []string
		text := "carry on"
		if s.c%3 != 0 {
			ts = []string{other}
			text = "@" + other + " yes"
		}
		say("the owner says %q in room %s", text, ri)
		return answers{byOwner: true, targets: ts}, r.owner(cockpitapi.RoomOwnerSend, ownerReq{Room: room, Text: text, ID: e.uniq("o")})
	case rOwnerSendLead:
		if lead == "" {
			return answers{}, 0
		}
		say("the owner answers the lead @%s in room %s", lead, ri)
		return answers{byOwner: true, targets: []string{lead}}, r.owner(cockpitapi.RoomOwnerSend, ownerReq{Room: room, Text: "@" + lead + " yes", ID: e.uniq("o")})
	case rDismiss:
		qs := append(r.openSeqs(room, false), r.openSeqs(room, true)...)
		if len(qs) == 0 {
			return answers{}, 0
		}
		q := qs[s.b%len(qs)]
		say("the owner dismisses #%d in room %s", q, ri)
		return answers{}, r.owner(cockpitapi.RoomOwnerDismiss, ownerReq{Room: room, Seq: q})
	case rMute:
		on := s.c%2 == 0
		say("the owner mutes(%v) @%s in room %s", on, seat, ri)
		return answers{}, r.owner(cockpitapi.RoomOwnerMute, ownerReq{Room: room, Seat: seat, On: flag(on)})
	case rSetLead:
		to := seat
		if s.c%4 == 0 {
			to = ""
		}
		say("the owner makes %q the lead of room %s", to, ri)
		return answers{}, r.owner(cockpitapi.RoomOwnerSetLead, ownerReq{Room: room, Seat: to})
	case rDelete:
		say("the owner deletes @%s", seat)
		code := r.owner(cockpitapi.RoomOwnerDeleteSeat, ownerReq{Seat: seat})
		if code == http.StatusOK {
			r.deleted[seat] = true
			wake := cockpitapi.WakeKindPoll
			if s.c%2 == 0 {
				wake = cockpitapi.WakeKindT3
			}
			n := e.seat(wake)
			r.seats = append(r.seats, n)
			for _, rm := range r.rooms {
				r.owner(cockpitapi.RoomOwnerAddMember, ownerReq{Room: rm, Seat: n})
			}
			say("  a new seat @%s (%s) joins every room", n, wake)
		}
		return answers{}, code
	case rRemove:
		say("the owner removes @%s from room %s", seat, ri)
		return answers{}, r.owner(cockpitapi.RoomOwnerRemoveMember, ownerReq{Room: room, Seat: seat})
	case rAdd:
		say("the owner adds @%s to room %s", seat, ri)
		return answers{}, r.owner(cockpitapi.RoomOwnerAddMember, ownerReq{Room: room, Seat: seat})
	case rLeave:
		say("@%s leaves room %s", seat, ri)
		return answers{}, e.post(e.tokA, cockpitapi.RouteRoomsLeave, target(room, seat)).Code
	case rBudget:
		b := 1 + s.c%3
		say("the owner sets the budget of room %s to %d", ri, b)
		return answers{}, r.owner(cockpitapi.RoomOwnerSetBudget, ownerReq{Room: room, Budget: &b})
	case rPause:
		on := s.c%2 == 0
		say("the owner pauses(%v) room %s", on, ri)
		return answers{}, r.owner(cockpitapi.RoomOwnerPause, ownerReq{Room: room, On: flag(on)})
	case rForce:
		say("the owner forces a turn of @%s in room %s", seat, ri)
		return answers{}, r.owner(cockpitapi.RoomOwnerForceTurn, ownerReq{Room: room, Seat: seat})
	case rClaim:
		say("the relay claims")
		w := e.claimAs(e.tokA, "machine-a", "ep")
		if w.Code == http.StatusOK {
			var resp cockpitapi.RelayClaimResponse
			_ = json.Unmarshal(w.Body.Bytes(), &resp)
			for _, t := range resp.Turns {
				if f, ok := t.TurnID.(float64); ok {
					r.handed = append(r.handed, int64(f))
				}
			}
		}
		return answers{}, w.Code
	case rDone:
		if len(r.handed) == 0 {
			return answers{}, 0
		}
		i := s.b % len(r.handed)
		id, ok := r.handed[i], s.c%3 != 0
		r.handed = slices.Delete(r.handed, i, i+1)
		say("the relay reports turn %d done ok=%v", id, ok)
		return answers{}, e.doneAs(e.tokA, "machine-a", id, ok, "boom").Code
	case rClock:
		d := []time.Duration{time.Minute, turnExpiry - time.Minute, turnExpiry + time.Minute, idleLimit + time.Minute}[s.c%4]
		say("the clock moves %s", d)
		e.clock.Advance(d)
		return answers{}, 0
	}
	return answers{}, 0
}

// observe reads one room as the owner sees it.
func (r *askRun) observe(room string) (cockpitapi.RoomDetailResponse, []cockpitapi.RoomMessageRecord) {
	d := r.e.detail(room)
	var all []cockpitapi.RoomMessageRecord
	since := 0
	for {
		page := r.e.transcript(room, fmt.Sprintf("?since_seq=%d&limit=%d", since, cockpitapi.RoomMessagesMaxLimit)).Messages
		all = append(all, page...)
		if len(page) < cockpitapi.RoomMessagesMaxLimit {
			return d, all
		}
		since = page[len(page)-1].Seq
	}
}

func (r *askRun) check(a answers) []violation {
	var out []violation
	for _, room := range r.rooms {
		d, msgs := r.observe(room)
		lead := d.Room.Lead
		holds, paused := false, d.Room.Status == cockpitapi.RoomStatusPaused
		cut := r.e.clock.Now().Add(-turnExpiry)
		for _, t := range d.Turns {
			switch t.Status {
			case cockpitapi.TurnRunning:
				holds = true
			case cockpitapi.TurnQueued:
				holds = holds || parseStamp(t.RequestedAt).After(cut)
			}
		}
		muted, member := map[string]bool{}, map[string]bool{}
		for _, m := range d.Members {
			member[m.Handle] = true
			muted[m.Handle] = m.State == cockpitapi.SeatStateMuted
		}
		prompts, budget := map[int]int{}, false
		for _, p := range d.Prompts {
			switch p.Kind {
			case cockpitapi.PromptAsk:
				prompts[p.Seq]++
			case cockpitapi.PromptBudget:
				budget = true
			}
		}
		open, all := map[int]cockpitapi.RoomMessageRecord{}, map[int]cockpitapi.RoomMessageRecord{}
		fwdOf := map[int]int{}
		for _, m := range msgs {
			all[m.Seq] = m
			if m.Ask == cockpitapi.AskOpen {
				open[m.Seq] = m
				if m.Forward != 0 {
					fwdOf[m.Forward] = m.Seq
				}
			}
		}
		for seq, n := range prompts {
			if n != 1 {
				out = append(out, violation{"one prompt", fmt.Sprintf("#%d is %d prompts", seq, n)})
			}
			if _, ok := open[seq]; !ok {
				out = append(out, violation{"prompt of a closed ask", fmt.Sprintf("#%d", seq)})
			}
		}
		for seq, m := range open {
			_, forwarded := fwdOf[seq]
			switch {
			case forwarded:
				if prompts[seq] != 0 {
					out = append(out, violation{"C: a forwarded ask is a prompt", fmt.Sprintf("#%d", seq)})
				}
			case m.AskTo != "":
				switch {
				case m.AskTo != lead:
					out = append(out, violation{"A/B: an ask with a seat that is not the lead", fmt.Sprintf("#%d to %q, lead %q", seq, m.AskTo, lead)})
				case muted[lead]:
					out = append(out, violation{"B: an ask with a muted lead", fmt.Sprintf("#%d", seq)})
				case !holds:
					out = append(out, violation{"A: an ask with the lead, no turn running and none queued within 20 minutes", fmt.Sprintf("#%d", seq)})
				case prompts[seq] != 0:
					out = append(out, violation{"both the lead's and the owner's", fmt.Sprintf("#%d", seq)})
				case r.ownerHeld[room][seq]:
					out = append(out, violation{"A: an ask went back from the owner to the lead", fmt.Sprintf("#%d to %q", seq, m.AskTo)})
				}
			default:
				if prompts[seq] != 1 {
					out = append(out, violation{"A: an ask to the owner is no prompt", fmt.Sprintf("#%d", seq)})
				}
				r.ownerHeld[room][seq] = true
			}
		}
		// What ended as answered since the last check.
		for seq, was := range r.open[room] {
			now, ok := all[seq]
			if !ok || now.Ask != cockpitapi.AskAnswered {
				continue
			}
			wasFwd := 0
			for f, fm := range r.open[room] {
				if fm.Forward == seq {
					wasFwd = f
				}
			}
			allowed := false
			switch {
			case a.byOwner:
				allowed = slices.Contains(a.targets, was.Author) ||
					(wasFwd != 0 && slices.Contains(a.targets, r.open[room][wasFwd].Author)) ||
					(was.Forward != 0 && slices.Contains(a.targets, r.open[room][was.Forward].Author))
			case a.byLead != "" && was.Forward == 0 && slices.Contains(a.targets, was.Author):
				switch {
				case wasFwd != 0:
					out = append(out, violation{"C: the lead's post answered a forwarded ask", fmt.Sprintf("#%d (forward #%d)", seq, wasFwd)})
				case was.AskTo == "":
					out = append(out, violation{"the lead's post ended an ask of the owner", fmt.Sprintf("#%d of @%s", seq, was.Author)})
				case was.AskTo != a.byLead:
					out = append(out, violation{"a lead's post ended an ask with another lead", fmt.Sprintf("#%d with @%s, answered by @%s", seq, was.AskTo, a.byLead)})
				}
				allowed = true
			}
			if !allowed {
				out = append(out, violation{"an ask answered by a step that may not answer it", fmt.Sprintf("#%d of @%s", seq, was.Author)})
			}
			if was.Forward != 0 {
				continue
			}
			asker := was.Author
			turn := false
			for _, t := range d.Turns {
				if t.Seat == asker && (t.Status == cockpitapi.TurnQueued || t.Status == cockpitapi.TurnRunning) {
					turn = true
				}
			}
			if !turn && !paused && !muted[asker] && member[asker] && !budget {
				out = append(out, violation{"E: an answered asker has no turn and the owner sees no reason", fmt.Sprintf("#%d of @%s", seq, asker)})
			}
		}
		r.open[room], r.lastLead[room] = open, lead
	}
	return out
}

// runStory plays a story in a fresh server and returns the first broken rule.
func runStory(t *testing.T, story []rStep, skip map[string]bool) (*violation, []string) {
	e := newEnv(t)
	defer e.stop()
	r := &askRun{e: e, deleted: map[string]bool{}, open: map[string]map[int]cockpitapi.RoomMessageRecord{},
		ownerHeld: map[string]map[int]bool{}, lastLead: map[string]string{}}
	for i := 0; i < 6; i++ {
		wake := cockpitapi.WakeKindPoll
		if i%2 == 1 {
			wake = cockpitapi.WakeKindT3
		}
		r.seats = append(r.seats, e.seat(wake))
	}
	for i := 0; i < 3; i++ {
		room := e.room(r.seats...)
		lead := r.seats[i]
		e.ownerOK(cockpitapi.RoomOwnerSetLead, ownerReq{Room: room, Seat: lead})
		r.rooms = append(r.rooms, room)
		r.open[room], r.ownerHeld[room], r.lastLead[room] = map[int]cockpitapi.RoomMessageRecord{}, map[int]bool{}, lead
	}
	for _, s := range story {
		a, code := r.step(s)
		if code >= 500 {
			return &violation{"server error", strconv.Itoa(code)}, r.story
		}
		for _, v := range r.check(a) {
			if !skip[v.rule] {
				return &v, r.story
			}
		}
	}
	return nil, r.story
}

// shrink removes steps one at a time while the same rule still breaks.
func shrink(t *testing.T, story []rStep, rule string) ([]rStep, *violation, []string) {
	best := story
	v, told := runStory(t, best, nil)
	for changed := true; changed; {
		changed = false
		for i := len(best) - 1; i >= 0; i-- {
			try := slices.Delete(slices.Clone(best), i, i+1)
			if tv, tt := runStory(t, try, nil); tv != nil && tv.rule == rule {
				best, v, told, changed = try, tv, tt, true
			}
		}
	}
	return best, v, told
}

func TestAsksRandomStateMachine(t *testing.T) {
	seeds, steps := 12, 60
	if s, err := strconv.Atoi(os.Getenv("ASKS_SEEDS")); err == nil {
		seeds = s
	}
	if s, err := strconv.Atoi(os.Getenv("ASKS_STEPS")); err == nil {
		steps = s
	}
	if testing.Short() {
		seeds = 5
	}
	found := map[string]bool{}
	for seed := uint64(1); seed <= uint64(seeds); seed++ {
		story := genStory(seed, steps)
		v, _ := runStory(t, story, found)
		if v == nil {
			continue
		}
		found[v.rule] = true
		_, sv, told := shrink(t, story, v.rule)
		t.Errorf("seed %d breaks %q: %s\nshortest story (%d steps):\n  %s", seed, sv.rule, sv.msg, len(told), strings.Join(told, "\n  "))
	}
}
