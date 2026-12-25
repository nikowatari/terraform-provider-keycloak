package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

// fcStep is what happened to one field in one change. report.py decides if that is an issue.
type fcStep struct {
	Resource string `json:"resource"`
	Field    string `json:"field"`
	Flags    string `json:"flags"`
	Test     string `json:"test"`   // the test that created the object
	Base     string `json:"base"`   // the other settings of the object: as in the "test", as "few" as possible, or "all"
	Action   string `json:"action"` // what was done with the field
	Key      string `json:"key,omitempty"`
	Origin   string `json:"origin"` // where the value comes from: "object", "sibling", "allowed", "other test", "made up"

	Before   string `json:"before"`
	Config   string `json:"config"`
	LatePlan string `json:"late_plan,omitempty"` // plan while the value wasn't known
	Plan     string `json:"plan"`
	After    string `json:"after"`            // what the provider reads from Keycloak after the apply
	Next     string `json:"next,omitempty"`   // the next plan, if it changes the field again
	Reread   string `json:"reread,omitempty"` // what the provider reads if its state has another value

	// hashes of complete configurations, see fcWrite
	World    string `json:"world,omitempty"`    // the objects that this one can refer to
	Was      string `json:"was,omitempty"`      // the configuration of the object until now, if it existed
	Now      string `json:"now,omitempty"`      // the new configuration
	Takeover string `json:"takeover,omitempty"` // for imports: the configuration of the object that already exists
	Ignored  bool   `json:"ignored,omitempty"`  // the field is in ignore_changes
	Changed  string `json:"changed,omitempty"`  // for references: ID of the other object that changes

	NoChange     bool     `json:"no_change,omitempty"` // the plan was empty
	Refused      bool     `json:"refused,omitempty"`   // the plan fails, but it wouldn't for a new object
	Replaced     bool     `json:"replaced,omitempty"`
	Skipped      bool     `json:"skipped,omitempty"`      // the plan was empty while the value wasn't known
	Inconsistent []string `json:"inconsistent,omitempty"` // fields that Terraform would reject because of the final plan
	Others       []string `json:"others,omitempty"`       // other fields that don't have the planned value
	NextOthers   []string `json:"next_others,omitempty"`  // other fields that the next plan changes
	Sent         string   `json:"sent,omitempty"`         // "yes" or "no", if the value can be found in the requests
	Lost         []string `json:"lost,omitempty"`         // settings in Keycloak that changed, but aren't in the plan
	Stage        string   `json:"stage,omitempty"`        // what failed: setup, validate, plan, apply or read
	Error        string   `json:"error,omitempty"`
	Status       int      `json:"status,omitempty"` // of the failed request to Keycloak
}

func fcEmit(s fcStep) {
	if len(s.Error) > 400 {
		s.Error = s.Error[:400]
	}
	fcAppendOut(s)
}

func fcAppendOut(v interface{}) {
	fcFileMu.Lock()
	defer fcFileMu.Unlock()
	fcAppend(os.Getenv("FIELD_CHECK_OUT"), v)
}

// fcDoneBefore has what an earlier run with the same output has finished, by resource.
var fcDoneBefore = func() map[string][]string {
	out := map[string][]string{}
	b, _ := os.ReadFile(os.Getenv("FIELD_CHECK_OUT"))
	for _, line := range strings.Split(string(b), "\n") {
		var x struct{ Done string }
		if strings.HasPrefix(line, `{"done"`) && json.Unmarshal([]byte(line), &x) == nil {
			typ, k, _ := strings.Cut(x.Done, " ")
			out[typ] = append(out[typ], k)
		}
	}
	return out
}()

type fcValue struct {
	v      cty.Value
	origin string
}

// fcRun changes the fields of one object. The object always goes back to its base configuration.
type fcRun struct {
	*fcTarget
	corpus *fcCorpus
	kind   string // see fcStep.Base
	base   cty.Value
	cur    fcObject
	at     cty.Value       // configuration of the current object
	first  fcObject        // the object that the test created
	noise  map[string]bool // fields that differ from the plan without any change
	driver string          // field that is changed to get an update, if the checked one is ignored
	why    error

	takeover string // hash of the configuration of the object that is imported
}

// fcProgress is shared by all tests of this run, so that every field is checked once.
type fcProgress struct {
	tries, busy, done map[string]int
	saved             map[string]bool // written to the output, so that another run can continue after a crash
	driver            string
	noDriver          int
}

var (
	fcProgressMu  sync.Mutex
	fcProgressAll = map[string]*fcProgress{}
)

func fcWith(typ string, f func(p *fcProgress)) {
	fcProgressMu.Lock()
	defer fcProgressMu.Unlock()
	p := fcProgressAll[typ]
	if p == nil {
		p = &fcProgress{tries: map[string]int{}, busy: map[string]int{}, done: map[string]int{}, saved: map[string]bool{}}
		for _, k := range fcDoneBefore[typ] {
			p.done[k], p.saved[k] = 1, true
		}
		fcProgressAll[typ] = p
	}
	f(p)
	for k, n := range p.done {
		if n > 0 && !p.saved[k] {
			p.saved[k] = true
			fcAppendOut(map[string]string{"done": typ + " " + k})
		}
	}
}

// fcCheckObject checks fields of an object that a test has just created. It returns the object as the test expects it.
func fcCheckObject(t *fcTarget, config cty.Value, created fcObject) (fcObject, bool) {
	part := fcPart{0, 1}
	if parts := fcParts(); parts != nil {
		p, ok := parts[t.typ]
		if !ok {
			return created, false
		}
		part = p
	}
	leaves := map[string]fcLeaf{}
	var mine []string
	for i, l := range fcLeaves(t.res, t.ty) {
		leaves[l.path] = l
		if i%part.count == part.index {
			mine = append(mine, l.path)
		}
	}
	set := func(path string) bool {
		for _, c := range t.siblings {
			for _, v := range fcGet(c, path) {
				if !fcEmpty(v) {
					return true
				}
			}
		}
		return false
	}
	corpus := fcLoadCorpus(t.typ, t.ty)
	// take prefers fields that have a value in this object, and leaves the others for later objects
	planned := func(k string) bool {
		test, ok := fcPlanned[t.typ][k]
		return !ok || test == t.test
	}
	take := func(prefix string, max int, unset bool) []fcLeaf {
		var out []fcLeaf
		fcWith(t.typ, func(p *fcProgress) {
			for _, pass := range []bool{true, false} {
				if !pass && !unset {
					break
				}
				for _, path := range mine {
					k := prefix + path
					if !planned(path) || len(out) >= max || p.done[k] > 0 || p.busy[k] > 0 || set(path) != pass || p.tries[k] >= 6 || (!pass && p.tries[k] >= 2) {
						continue
					}
					if leaves[path].s.WriteOnly != (prefix == "secret ") {
						continue
					}
					if fcPlanned == nil && (!pass && corpus.set[path] && p.tries[k] == 0) || fcPlanned == nil && (pass && len(t.siblings) == 1 && corpus.changes[path] && p.tries[k] == 0) {
						continue
					}
					p.busy[k]++
					p.tries[k]++
					out = append(out, leaves[path])
				}
			}
		})
		return out
	}
	finish := func(prefix string, l fcLeaf, ok bool) {
		fcWith(t.typ, func(p *fcProgress) {
			delete(p.busy, prefix+l.path)
			if ok {
				p.done[prefix+l.path]++
			}
		})
	}
	r := &fcRun{fcTarget: t, corpus: corpus, kind: "test", base: config, cur: created, at: config, first: created}
	fields, secrets := take("", 40, true), take("secret ", 5, false)
	few, all := false, ""
	fcWith(t.typ, func(p *fcProgress) {
		once := func(k string) bool {
			if !planned(k) || p.done[k] > 0 || p.busy[k] > 0 || p.tries[k] >= 3 {
				return false
			}
			p.tries[k]++
			p.busy[k]++
			return true
		}
		few = once("few")
		// the test with the most references, and the one with the most settings
		for _, k := range []string{"all", "most"} {
			if part.index == 0 && all == "" && once(k) {
				all = k
			}
		}
	})
	if len(fields)+len(secrets) == 0 && !few && all == "" {
		return created, false
	}
	r.findNoise()
	r.findDriver()
	for _, l := range fields {
		finish("", l, !fcLate() && r.field(l))
	}
	for _, l := range secrets {
		finish("secret ", l, !fcLate() && r.recreate() && r.secret(l))
	}
	if few {
		ok := false
		if !fcLate() && r.recreate() {
			if c, found := r.fewest(); found {
				f := &fcRun{fcTarget: t, corpus: r.corpus, kind: "few", base: c, cur: r.cur, driver: r.driver, first: r.first}
				if ok = f.recreate(); ok {
					f.findNoise()
					for _, path := range mine {
						if l := leaves[path]; !l.s.WriteOnly && !strings.Contains(path, ".") && !fcLate() {
							f.fieldWithFewSettings(l)
						}
					}
				}
				r.cur = f.cur
			}
		}
		fcWith(t.typ, func(p *fcProgress) { delete(p.busy, "few"); p.done["few"] += fcBool(ok) })
	}
	if all != "" {
		ok := !fcLate() && r.recreate() && r.allSettings()
		if !ok {
			fcEmit(fcStep{Resource: t.typ, Field: "*", Test: t.test, Base: "all", Action: "create", Stage: "setup", Error: fmt.Sprint("the object with all settings can't be created: ", r.why)})
		}
		fcWith(t.typ, func(p *fcProgress) { delete(p.busy, all); p.done[all] += fcBool(ok) })
	}
	if !r.recreate() {
		return created, false
	}
	r.cleanUp(r.cur.state)
	return r.cur, true
}

var fcUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-`)

var fcRandom = regexp.MustCompile(`tf.acc`)

func fcLate() bool { return time.Now().After(fcDeadline) }

func fcBool(b bool) int {
	if b {
		return 1
	}
	return 0
}

// values returns up to n values that aren't empty: the ones that are most likely to work come first.
func (r *fcRun) values(l fcLeaf, n int) []fcValue {
	seen := map[string]bool{}
	var out []fcValue
	add := func(v cty.Value, origin string) {
		if v.IsKnown() && !fcEmpty(v) && !seen[fcText(v)] && len(out) < n {
			seen[fcText(v)] = true
			out = append(out, fcValue{v, origin})
		}
	}
	add(fcFirst(r.base, l.path), "object")
	if s, ok := l.s.Default.(string); ok && l.ty == cty.String {
		add(cty.StringVal(s), "allowed")
	}
	for _, v := range fcOtherReferences(r.known, fcFirst(r.base, l.path)) {
		add(v, "sibling")
	}
	for _, c := range r.siblings {
		for _, v := range fcGet(c, l.path) {
			add(v, "sibling")
		}
	}
	// what the test itself uses later, apart from IDs, which are different every time
	for i, c := range r.corpus.configs {
		for _, v := range fcGet(c, l.path) {
			if r.corpus.tests[i] == r.test && !fcUUID.MatchString(fcText(v)) {
				add(v, "other test")
			}
		}
	}
	if l.ty == cty.String {
		for _, x := range fcHints(l.path) {
			add(cty.StringVal(x), "made up")
		}
	}
	for i := len(r.corpus.configs) - 1; i >= 0; i-- {
		for _, v := range fcGet(r.corpus.configs[i], l.path) {
			add(v, "other test")
		}
	}
	switch {
	case l.ty == cty.Bool:
		add(cty.True, "allowed")
	case l.ty == cty.String:
		add(cty.StringVal("check-a"), "made up")
		add(cty.StringVal("check-b"), "made up")
	case l.ty == cty.Number:
		add(cty.NumberIntVal(7), "made up")
		add(cty.NumberIntVal(9), "made up")
	case l.ty.IsMapType() && l.ty.ElementType() == cty.String:
		add(cty.MapVal(map[string]cty.Value{"check-a": cty.StringVal("one"), "check-b": cty.StringVal("two")}), "made up")
	case fcIsList(l.ty) && l.ty.ElementType() == cty.String:
		add(fcList(l.ty, []cty.Value{cty.StringVal("check-a"), cty.StringVal("check-b")}), "made up")
	}
	return out
}

// allowed returns the values that the schema allows, if there is a list of them.
func (r *fcRun) allowed(l fcLeaf) []fcValue {
	if l.ty != cty.String {
		return nil
	}
	c, ok := r.with(l.path, cty.StringVal("check-invalid"))
	if !ok {
		return nil
	}
	err := r.validate(c)
	if err == nil {
		return nil
	}
	var out []fcValue
	for _, x := range fcAllowed(err.Error()) {
		out = append(out, fcValue{cty.StringVal(x), "allowed"})
	}
	return out
}

// block finds a block in the corpus, preferably one with many settings that has a value for the rest of the path.
func (c *fcCorpus) block(path, rest string) (cty.Value, bool) {
	best, score := cty.NilVal, 0
	for _, v := range c.configs {
		for _, b := range fcGet(v, path) {
			if b.IsNull() || !b.CanIterateElements() || b.LengthInt() == 0 {
				continue
			}
			s := len(fcText(b))
			if fcEmpty(fcFirst(b.AsValueSlice()[0], rest)) {
				s -= 1000000
			}
			if best == cty.NilVal || s > score {
				best, score = b, s
			}
		}
	}
	return best, best != cty.NilVal
}

// fcSet sets a value. If the block around it doesn't exist, one is taken from the corpus.
func fcSet(c *fcCorpus, v cty.Value, done string, path []string, val cty.Value) (cty.Value, bool) {
	m, k := v.AsValueMap(), path[0]
	if len(path) == 1 {
		m[k] = val
		return cty.ObjectVal(m), true
	}
	b, ty := m[k], v.Type().AttributeType(k)
	if b.IsNull() || b.LengthInt() == 0 {
		var ok bool
		if b, ok = c.block(done+k, strings.Join(path[1:], ".")); !ok {
			return v, false
		}
	}
	elements := b.AsValueSlice()
	e, ok := fcSet(c, elements[0], done+k+".", path[1:], val)
	if !ok {
		return v, false
	}
	elements[0] = e
	m[k] = fcList(ty, elements)
	return cty.ObjectVal(m), true
}

// with returns the base configuration with another value for one field. Fields that can't be used together with it are unset.
func (r *fcRun) with(path string, v cty.Value) (cty.Value, bool) {
	c, ok := fcSet(r.corpus, r.base, "", strings.Split(path, "."), v)
	if !ok || (v.IsKnown() && v.IsNull()) {
		return c, ok
	}
	byPath := map[string]fcLeaf{}
	for _, l := range fcLeaves(r.res, r.ty) {
		byPath[l.path] = l
	}
	for _, o := range append(append([]string{}, byPath[path].s.ConflictsWith...), byPath[path].s.ExactlyOneOf...) {
		other, ok := byPath[strings.ReplaceAll(o, ".0", "")]
		if !ok || other.path == path {
			continue
		}
		for _, x := range fcGet(c, other.path) {
			if !x.IsNull() {
				if c2, ok := fcSet(r.corpus, c, "", strings.Split(other.path, "."), fcUnset(other)); ok {
					c = c2
				}
				break
			}
		}
	}
	return c, true
}

func fcUnset(l fcLeaf) cty.Value {
	if l.block {
		return fcList(l.ty, nil)
	}
	return cty.NullVal(l.ty)
}

func (r *fcRun) recreate() bool {
	if !r.cur.state.IsNull() {
		_ = r.destroy(r.cur)
	}
	r.cur, r.why = r.none(), nil
	for i := 0; i < 2; i++ {
		r.cleanUp(r.none().state)
		o, err := r.change(r.cur, r.base)
		if err == nil {
			r.cur, r.at = o, r.base
			return true
		}
		r.why = err
		if !o.state.IsNull() {
			_ = r.destroy(o)
		}
		// an object that is left over from a failed change still has the ID or the name
		if !r.first.state.IsNull() {
			_ = r.destroy(r.first)
		}
		if m := r.base.AsValueMap(); strings.Contains(err.Error(), "409") && m["name"] != cty.NilVal && m["name"].Type() == cty.String && !m["name"].IsNull() {
			m["name"] = cty.StringVal(m["name"].AsString() + "x")
			r.base = cty.ObjectVal(m)
		}
	}
	return false
}

func (r *fcRun) alive() bool {
	if r.cur.state.IsNull() {
		return r.recreate()
	}
	n, _, err := r.read(r.cur)
	if err != nil || n.state.IsNull() {
		r.cur = r.none()
		return r.recreate()
	}
	r.cur = n
	return true
}

// goTo brings the object to a configuration without looking at the result.
func (r *fcRun) goTo(config cty.Value) bool {
	for i := 0; i < 2; i++ {
		if !r.alive() {
			return false
		}
		o, err := r.change(r.cur, config)
		if err == nil {
			r.cur, r.at = o, config
			return true
		}
		if !r.recreate() {
			return false
		}
	}
	return false
}

// findNoise looks for fields that never match the plan, so that they aren't blamed on other fields.
func (r *fcRun) findNoise() {
	r.noise = map[string]bool{}
	if !r.alive() {
		return
	}
	if p, err := r.plan(r.cur, r.base); err == nil {
		for _, k := range fcDifferences(p.state, r.cur.state) {
			r.noise[k] = true
		}
	}
}

// fcDifferences returns the top level fields with a known value in planned that differ in state.
func fcDifferences(planned, state cty.Value) []string {
	var out []string
	if planned.IsNull() || state.IsNull() {
		return out
	}
	for k, v := range planned.AsValueMap() {
		if v.IsWhollyKnown() && !fcSame(v, state.GetAttr(k)) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// fcDescribe returns "field: old -> new". For a block with one element, it names the fields in the block.
func fcDescribe(path string, a, b cty.Value) []string {
	if fcIsList(a.Type()) && a.Type().ElementType().IsObjectType() && !a.IsNull() && !b.IsNull() && a.LengthInt() == 1 && b.LengthInt() == 1 {
		var out []string
		x, y := a.AsValueSlice()[0], b.AsValueSlice()[0]
		for _, k := range fcDifferences(x, y) {
			out = append(out, fcDescribe(path+"."+k, x.GetAttr(k), y.GetAttr(k))...)
		}
		return out
	}
	return []string{path + ": " + fcText(a) + " -> " + fcText(b)}
}

// findDriver looks for a simple field that can be changed, preferably a text.
func (r *fcRun) findDriver() {
	known, tries := "", 0
	fcWith(r.typ, func(p *fcProgress) { known, tries = p.driver, p.noDriver })
	if known != "" || tries >= 2 {
		r.driver = known
		return
	}
	rank := func(p string) int {
		for i, x := range []string{"description", "display_name", "gui_order", "first_name", "priority", "enabled"} {
			if p == x {
				return i
			}
		}
		return 99
	}
	var simple []fcLeaf
	for _, l := range fcLeaves(r.res, r.ty) {
		if (l.ty == cty.String || l.ty == cty.Bool || l.ty == cty.Number) && !strings.Contains(l.path, ".") && !l.s.ForceNew && !l.s.WriteOnly && l.path != "name" {
			simple = append(simple, l)
		}
	}
	sort.SliceStable(simple, func(i, j int) bool { return rank(simple[i].path) < rank(simple[j].path) })
	for i, l := range simple {
		if i >= 8 || known != "" {
			break
		}
		v, ok := r.otherValue(l)
		if !ok || !r.alive() {
			continue
		}
		c, ok := r.with(l.path, v)
		if !ok {
			continue
		}
		if o, err := r.change(r.cur, c); err == nil {
			r.cur = o
			if fcTextAt(o.state, l.path) == fcText(v) {
				known = l.path
			}
		}
		r.goTo(r.base)
	}
	r.driver = known
	fcWith(r.typ, func(p *fcProgress) {
		if known != "" {
			p.driver = known
		} else {
			p.noDriver++
		}
	})
}

// otherValue returns a value that the object doesn't have.
func (r *fcRun) otherValue(l fcLeaf) (cty.Value, bool) {
	now := fcTextAt(r.cur.state, l.path)
	if l.ty == cty.Bool {
		return cty.BoolVal(now != "true"), true
	}
	for _, v := range append(r.allowed(l), r.values(l, 8)...) {
		if c, ok := r.with(l.path, v.v); ok && fcText(v.v) != now && r.validate(c) == nil {
			return v.v, true
		}
	}
	return cty.NilVal, false
}

// step changes the object, and writes down what happened to the field.
//
// late is the configuration of the first plan, if a value is known only after the apply. planned is the configuration
// of the plan if it differs from the one of the apply, which is the case for fields in ignore_changes.
func (r *fcRun) step(l fcLeaf, action string, v fcValue, config, late, planned cty.Value) bool {
	existed, at := !r.cur.state.IsNull(), r.at
	out := r.try(l, action, v, config, late, planned)
	if out.Status >= 500 && v.origin != "other test" && v.origin != "made up" {
		// make sure that it isn't a random failure
		again := existed && r.goTo(at)
		if !existed {
			if !r.cur.state.IsNull() {
				_ = r.destroy(r.cur)
			}
			r.cur, again = r.none(), true
		}
		if again {
			out = r.try(l, action, v, config, late, planned)
		}
	}
	if out.Error == "" {
		r.at = config
	}
	fcEmit(out)
	return out.Error == ""
}

func (r *fcRun) try(l fcLeaf, action string, v fcValue, config, late, planned cty.Value) (out fcStep) {
	action, key, _ := strings.Cut(action, ":")
	out = fcStep{Resource: r.typ, Field: l.path, Flags: l.flags(), Test: r.test, Base: r.kind, Action: action, Key: key, Origin: v.origin,
		Before: fcTextAt(r.cur.state, l.path), Config: fcTextAt(config, l.path),
		World: r.world, Now: fcWriteConfig(config, late), Takeover: r.takeover, Ignored: planned != cty.NilVal}
	if !r.cur.state.IsNull() {
		out.Was = fcWriteConfig(r.at, cty.NilVal)
	}
	defer func() {
		if x := recover(); x != nil {
			out.Stage, out.Error = "check", fmt.Sprint(x)
		}
	}()
	fail := func(stage string, err error, req *fcRequests) fcStep {
		out.Stage, out.Error = stage, err.Error()
		if req != nil {
			out.Status = req.status
		}
		return out
	}
	if err := r.validate(config); err != nil {
		return fail("validate", err, nil)
	}
	if planned == cty.NilVal {
		planned = config
	}
	root := strings.Split(l.path, ".")[0]
	others := func(a, b cty.Value) []string {
		var list []string
		for _, k := range fcDifferences(a, b) {
			if k != root && !r.noise[k] {
				list = append(list, fcDescribe(k, a.GetAttr(k), b.GetAttr(k))...)
			}
		}
		return list
	}

	prior := r.cur
	first := fcPlan{}
	if late != cty.NilVal {
		if err := r.validate(late); err != nil {
			return fail("validate", err, nil)
		}
		var err error
		if first, err = r.plan(prior, late); err != nil {
			return fail("plan", err, nil)
		}
		out.LatePlan = fcTextAt(first.state, l.path)
		if !prior.state.IsNull() && first.state.RawEquals(prior.state) {
			out.Skipped, out.Plan, out.After = true, out.Before, out.Before
			return out
		}
	}
	p, err := r.plan(prior, planned)
	if err != nil {
		if !prior.state.IsNull() {
			_, e := r.plan(r.none(), planned)
			out.Refused = e == nil
		}
		return fail("plan", err, nil)
	}
	if late != cty.NilVal && !p.replace {
		for k, x := range first.state.AsValueMap() {
			if x.IsWhollyKnown() && !x.RawEquals(p.state.GetAttr(k)) {
				out.Inconsistent = append(out.Inconsistent, k)
			}
		}
		sort.Strings(out.Inconsistent)
	}
	out.Plan = fcTextAt(p.state, l.path)
	if !prior.state.IsNull() && p.state.RawEquals(prior.state) {
		out.NoChange, out.After = true, out.Before
		return out
	}
	if p.replace && !prior.state.IsNull() {
		out.Replaced = true
		if err := r.destroy(prior); err != nil {
			return fail("destroy", err, nil)
		}
		r.cur = r.none()
		prior = r.cur
		if p, err = r.plan(prior, planned); err != nil {
			return fail("plan", err, nil)
		}
		out.Plan = fcTextAt(p.state, l.path)
	}
	next, req, err := r.apply(prior, p.state, p.private, config)
	if err != nil {
		// Terraform keeps the object in the state after a failed update
		if !next.state.IsNull() {
			if n, _, e := r.read(next); e == nil {
				r.cur = n
			}
		}
		if (req.status == 0 || v.origin == "other test" || v.origin == "made up") && !prior.state.IsNull() && planned.RawEquals(config) {
			// is the value wrong, or only the change? It should work if a new object can have it
			if r.destroy(r.cur) == nil {
				r.cur = r.none()
				if n, e := r.change(r.cur, config); e == nil {
					r.cur, out.Refused = n, true
				} else if !n.state.IsNull() {
					_ = r.destroy(n)
				}
			}
		}
		return fail("apply", err, req)
	}
	if next.state.IsNull() {
		r.cur = next
		return fail("apply", errors.New("the object is gone"), req)
	}
	for _, s := range fcStrings(v.v) {
		if len(s) > 3 {
			quoted, _ := json.Marshal(s)
			out.Sent = "no"
			for _, b := range req.bodies {
				if strings.Contains(b, strings.Trim(string(quoted), `"`)) {
					out.Sent = "yes"
				}
			}
			break
		}
	}
	got, req, err := r.read(next)
	if err != nil {
		return fail("read", err, req)
	}
	r.cur = got
	if got.state.IsNull() {
		return fail("read", errors.New("the object is gone"), req)
	}
	out.After = fcTextAt(got.state, l.path)
	out.Others = others(p.state, got.state)
	out.Reread = r.reread(l, got)
	n, err := r.plan(got, planned)
	if err != nil {
		return fail("next plan", err, nil)
	}
	if a := fcTextAt(n.state, l.path); a != out.After {
		out.Next = a
	}
	out.NextOthers = others(n.state, got.state)
	return out
}

// reread reads the object with another value in the state, to see if the value really comes from Keycloak.
func (r *fcRun) reread(l fcLeaf, o fcObject) string {
	other := cty.NilVal
	switch {
	case l.block && !strings.Contains(l.path, ".") && fcEmpty(fcFirst(o.state, l.path)):
		// a block that Keycloak doesn't have
		for _, c := range r.corpus.configs {
			for _, b := range fcGet(c, l.path) {
				if !fcEmpty(b) {
					other = b
				}
			}
		}
	case l.block:
	case l.ty == cty.String:
		other = cty.StringVal("check-marker")
	case l.ty == cty.Bool:
		other = cty.BoolVal(fcTextAt(o.state, l.path) != "true")
	case l.ty == cty.Number:
		other = cty.NumberIntVal(987654)
	case l.ty.IsMapType() && l.ty.ElementType() == cty.String:
		other = cty.MapVal(map[string]cty.Value{"check-marker": cty.StringVal("x")})
	case fcIsList(l.ty) && l.ty.ElementType() == cty.String:
		other = fcList(l.ty, []cty.Value{cty.StringVal("check-marker")})
	}
	if other == cty.NilVal {
		return ""
	}
	s, ok := fcSet(&fcCorpus{}, o.state, "", strings.Split(l.path, "."), other)
	if !ok {
		return ""
	}
	n, _, err := r.read(fcObject{s, o.private})
	if err != nil || n.state.IsNull() {
		return ""
	}
	if l.block && !fcSame(fcFirst(n.state, l.path), other) {
		return "" // the next plan shows a difference
	}
	return fcTextAt(n.state, l.path)
}

// fcIsAlias tells if an object without the value couldn't be deleted any more, because the alias is a part of all requests.
func fcIsAlias(l fcLeaf) bool { return l.path == "alias" && l.s.Required }

type fcChange struct {
	action string
	value  fcValue
	late   cty.Value // the value in the first plan, if it is known only after the apply
}

// changes returns all changes for a field that has the value from now. other is a second value, if there is one.
func fcChanges(l fcLeaf, now, other fcValue) []fcChange {
	var out []fcChange
	add := func(action string, v cty.Value, origin string, late cty.Value) {
		out = append(out, fcChange{action, fcValue{v, origin}, late})
	}
	unknown := cty.UnknownVal(l.ty)
	if other.v != cty.NilVal {
		add("change", other.v, other.origin, cty.NilVal)
		if !l.block {
			add("change-late", other.v, other.origin, unknown)
		}
	}
	if zero, ok := fcZero(l.ty); ok && !fcIsAlias(l) {
		add("clear", zero, "empty", cty.NilVal)
		if !l.block {
			add("clear-late", zero, "empty", unknown)
		}
	}
	if !l.s.Required && !l.block {
		add("remove", cty.NullVal(l.ty), "empty", cty.NilVal)
	}
	if fcIsList(l.ty) && now.v.LengthInt() > 1 {
		add("remove-one", fcList(l.ty, now.v.AsValueSlice()[1:]), now.origin, cty.NilVal)
	}
	if fcIsList(l.ty) && !l.block && l.ty.ElementType() == cty.String && other.v != cty.NilVal {
		add("change-late-element", other.v, other.origin, fcList(l.ty, append(other.v.AsValueSlice()[1:], cty.UnknownVal(cty.String))))
	}
	if !l.ty.IsMapType() || l.ty.ElementType() != cty.String {
		return out
	}
	edit := func(f func(m map[string]cty.Value)) cty.Value {
		m := map[string]cty.Value{}
		for k, v := range now.v.AsValueMap() {
			m[k] = v
		}
		f(m)
		if len(m) == 0 {
			return cty.MapValEmpty(cty.String)
		}
		return cty.MapVal(m)
	}
	put := func(k string, v cty.Value) cty.Value { return edit(func(m map[string]cty.Value) { m[k] = v }) }
	var keys []string
	for k := range now.v.AsValueMap() {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for i, k := range keys {
		if i > 5 {
			break
		}
		if i < 2 && now.v.AsValueMap()[k].IsKnown() && !now.v.AsValueMap()[k].IsNull() {
			v := cty.StringVal(fcOtherText(now.v.AsValueMap()[k].AsString()))
			add("key-change:"+k, put(k, v), "made up", cty.NilVal)
			add("key-change-late:"+k, put(k, v), "made up", put(k, cty.UnknownVal(cty.String)))
		}
		add("key-clear:"+k, put(k, cty.StringVal("")), "empty", cty.NilVal)
		add("key-remove:"+k, edit(func(m map[string]cty.Value) { delete(m, k) }), "empty", cty.NilVal)
		add("key-clear-late:"+k, put(k, cty.StringVal("")), "empty", put(k, cty.UnknownVal(cty.String)))
	}
	add("key-add-empty", put("check-empty", cty.StringVal("")), "empty", cty.NilVal)
	if other.v != cty.NilVal {
		for k, v := range other.v.AsValueMap() {
			add("key-set-late:"+k, put(k, v), other.origin, put(k, cty.UnknownVal(cty.String)))
			break
		}
	}
	return out
}

// fcOtherText returns another text of the same kind.
func fcOtherText(s string) string {
	if n, err := strconv.Atoi(s); err == nil {
		return strconv.Itoa(n + 1)
	}
	switch s {
	case "true":
		return "false"
	case "false":
		return "true"
	}
	return "new-value"
}

// field runs all changes of one field. The result says if a value could be set.
func (r *fcRun) field(l fcLeaf) bool {
	if !r.alive() {
		fcEmit(fcStep{Resource: r.typ, Field: l.path, Flags: l.flags(), Test: r.test, Base: r.kind, Stage: "setup", Error: fmt.Sprint("the object can't be created: ", r.why)})
		return false
	}
	now, c1, ok := r.setAny(l)
	if !ok {
		return false
	}
	other := r.second(l, now)
	changes := fcChanges(l, now, other)
	if real, ok := r.realValue(l, now, other); ok {
		changes = append(changes, fcChange{"change", real, cty.NilVal})
	}
	for _, ch := range changes {
		c, ok := r.with(l.path, ch.value.v)
		if !ok {
			continue
		}
		late := cty.NilVal
		if ch.late != cty.NilVal {
			if late, ok = r.with(l.path, ch.late); !ok {
				continue
			}
		}
		if !r.goTo(c1) {
			break
		}
		r.step(l, ch.action, ch.value, c, late, cty.NilVal)
		if ch.action == "remove" {
			if late, ok := r.with(l.path, cty.UnknownVal(l.ty)); ok {
				r.step(l, "set-late", now, c1, late, cty.NilVal)
			}
		}
	}
	r.ignored(l, now, other, c1)
	r.create(l, now, c1)
	r.reset(l)
	return true
}

// reset goes back to the base configuration. If the field can't be changed back, that would be blamed on other fields.
func (r *fcRun) reset(l fcLeaf) {
	if root := strings.Split(l.path, ".")[0]; r.goTo(r.base) {
		if p, err := r.plan(r.none(), r.base); err == nil {
			if v := p.state.GetAttr(root); !v.IsWhollyKnown() || fcSame(v, r.cur.state.GetAttr(root)) {
				return
			}
		}
	}
	r.recreate()
}

// setAny finds a value that works.
func (r *fcRun) setAny(l fcLeaf) (fcValue, cty.Value, bool) {
	vals := r.values(l, 6)
	if a := r.allowed(l); len(a) > 0 {
		if len(vals) > 0 && vals[0].origin == "object" {
			a = append(vals[:1:1], a...)
		}
		vals = a
	}
	for _, v := range vals {
		c, ok := r.with(l.path, v.v)
		if !ok {
			fcEmit(fcStep{Resource: r.typ, Field: l.path, Flags: l.flags(), Test: r.test, Base: r.kind, Stage: "setup", Error: "no test has the block that the field belongs to"})
			return fcValue{}, cty.NilVal, false
		}
		if r.step(l, "set", v, c, cty.NilVal, cty.NilVal) {
			return v, c, true
		}
		if !r.alive() {
			break
		}
	}
	return fcValue{}, cty.NilVal, false
}

// second finds another valid value.
func (r *fcRun) second(l fcLeaf, now fcValue) fcValue {
	vals := r.values(l, 8)
	if a := r.allowed(l); len(a) > 0 {
		vals = a
	}
	for _, v := range vals {
		if fcText(v.v) != fcText(now.v) {
			if c, ok := r.with(l.path, v.v); ok && r.validate(c) == nil {
				return v
			}
		}
	}
	return fcValue{}
}

// realValue finds a value of another test that isn't random or made up, if the other value is. A random name is no valid certificate, for example.
func (r *fcRun) realValue(l fcLeaf, now, other fcValue) (fcValue, bool) {
	if l.ty != cty.String || other.v == cty.NilVal || other.origin != "made up" && !fcRandom.MatchString(fcText(other.v)) {
		return fcValue{}, false
	}
	for _, c := range r.corpus.configs {
		for _, v := range fcGet(c, l.path) {
			if v.IsKnown() && !fcEmpty(v) && !fcSame(v, now.v) && !fcRandom.MatchString(fcText(v)) && !fcUUID.MatchString(fcText(v)) {
				if c, ok := r.with(l.path, v); ok && r.validate(c) == nil {
					return fcValue{v, "other test"}, true
				}
			}
		}
	}
	return fcValue{}, false
}

// ignored changes the configuration of a field that is in ignore_changes, together with another field. Terraform plans
// with the old value then, but the provider can see the new one in the raw configuration.
func (r *fcRun) ignored(l fcLeaf, now, other fcValue, c1 cty.Value) {
	if r.driver == "" || strings.Split(l.path, ".")[0] == r.driver || l.s.ForceNew {
		return
	}
	zero, _ := fcZero(l.ty)
	for _, x := range []struct {
		action string
		v      cty.Value
	}{{"ignore-change", other.v}, {"ignore-clear", zero}, {"ignore-remove", fcUnset(l)}} {
		if x.v == cty.NilVal || (x.action == "ignore-remove" && l.s.Required) {
			continue
		}
		raw, ok := r.with(l.path, x.v)
		if !ok || r.validate(raw) != nil || !r.goTo(c1) {
			continue
		}
		var driver fcLeaf
		for _, d := range fcLeaves(r.res, r.ty) {
			if d.path == r.driver {
				driver = d
			}
		}
		v, ok := r.otherValue(driver)
		if !ok {
			return
		}
		a, b := raw.AsValueMap(), c1.AsValueMap()
		a[r.driver], b[r.driver] = v, v
		if r.validate(cty.ObjectVal(a)) != nil || r.validate(cty.ObjectVal(b)) != nil {
			return // the fields exclude each other
		}
		r.step(l, x.action, fcValue{now.v, now.origin}, cty.ObjectVal(a), cty.NilVal, cty.ObjectVal(b))
	}
}

// create creates and imports the object with every kind of value.
func (r *fcRun) create(l fcLeaf, now fcValue, c1 cty.Value) {
	type variant struct {
		name  string
		value fcValue
		late  bool
	}
	variants := []variant{{"", now, false}}
	if zero, ok := fcZero(l.ty); ok && !fcIsAlias(l) {
		variants = append(variants, variant{"-empty", fcValue{zero, "empty"}, false})
	}
	if !l.s.Required && !l.block {
		variants = append(variants, variant{"-unset", fcValue{cty.NullVal(l.ty), "empty"}, false})
	}
	if !l.block {
		variants = append(variants, variant{"-late", now, true})
	}
	for _, x := range variants {
		c, ok := r.with(l.path, x.value.v)
		if !ok {
			continue
		}
		late := cty.NilVal
		if x.late {
			late, _ = r.with(l.path, cty.UnknownVal(l.ty))
		}
		if !r.cur.state.IsNull() {
			if err := r.destroy(r.cur); err != nil {
				break
			}
			r.cur = r.none()
		}
		if ok := r.step(l, "create"+x.name, x.value, c, late, cty.NilVal); ok && (x.name == "-unset" || l.block && x.name == "-empty") {
			r.step(l, "add", now, c1, cty.NilVal, cty.NilVal)
		}
	}
	if imp, ok := r.res.Schema["import"]; !ok || imp.Type != schema.TypeBool {
		return
	}
	for _, x := range variants {
		if c, ok := r.with(l.path, x.value.v); ok && !x.late && r.goTo(c1) {
			i := r.importing(c)
			i.takeover = fcWriteConfig(c1, cty.NilVal)
			i.step(l, "import"+x.name, x.value, i.base, cty.NilVal, cty.NilVal)
		}
	}
}

// importing returns a run that takes over the current object with import = true.
func (r *fcRun) importing(config cty.Value) *fcRun {
	m := config.AsValueMap()
	m["import"] = cty.True
	return &fcRun{fcTarget: r.fcTarget, corpus: r.corpus, kind: r.kind, base: cty.ObjectVal(m), cur: r.none(), driver: r.driver}
}

// fewest removes as many settings as possible from the base configuration.
func (r *fcRun) fewest() (cty.Value, bool) {
	before := r.base
	defer func() { r.base = before }()
	unset := func(leaves ...fcLeaf) bool {
		c := r.base
		m := c.AsValueMap()
		for _, l := range leaves {
			m[l.path] = fcUnset(l)
		}
		n := cty.ObjectVal(m)
		if r.validate(n) != nil {
			return false
		}
		if _, err := r.plan(r.none(), n); err != nil {
			return false
		}
		if r.base = n; r.recreate() {
			return true
		}
		r.base = c
		return false
	}
	var left []fcLeaf
	for _, l := range fcLeaves(r.res, r.ty) {
		if strings.Contains(l.path, ".") || l.s.Required || r.base.GetAttr(l.path).IsNull() || (l.block && r.base.GetAttr(l.path).LengthInt() == 0) {
			continue
		}
		if !unset(l) {
			left = append(left, l)
		}
	}
	// some settings can only be removed together, such as a flow and its redirect URIs
	for i := 0; i < len(left) && len(left) <= 8; i++ {
		for j := i + 1; j < len(left); j++ {
			if unset(left[i], left[j]) {
				left = append(left[:j], left[j+1:]...)
				left = append(left[:i], left[i+1:]...)
				i--
				break
			}
		}
	}
	return r.base, r.recreate()
}

// fieldWithFewSettings runs the changes that can depend on other fields, on an object that has almost none of them.
func (r *fcRun) fieldWithFewSettings(l fcLeaf) {
	if !r.alive() {
		return
	}
	now, c1, ok := r.setAny(l)
	if !ok {
		return
	}
	r.createAndUpdate(l, now, c1)
	// all allowed values, one after the other, and back to the first one
	if a := r.allowed(l); len(a) > 1 && len(a) <= 12 {
		for _, v := range append(a, now) {
			if c, ok := r.with(l.path, v.v); ok && !r.step(l, "change", v, c, cty.NilVal, cty.NilVal) && !r.goTo(c1) {
				return
			}
		}
	}
	for _, x := range []fcChange{{"clear", fcValue{cty.NilVal, "empty"}, cty.NilVal}, {"remove", fcValue{fcUnset(l), "empty"}, cty.NilVal}} {
		if x.action == "clear" {
			if x.value.v, ok = fcZero(l.ty); !ok || fcIsAlias(l) {
				continue
			}
		} else if l.s.Required {
			continue
		}
		if c, ok := r.with(l.path, x.value.v); ok && r.goTo(c1) {
			r.step(l, x.action, x.value, c, cty.NilVal, cty.NilVal)
		}
	}
	r.ignored(l, now, r.second(l, now), c1)
	r.reset(l)
}

// createAndUpdate creates the object with the field, and then changes something else. That has to work as well.
func (r *fcRun) createAndUpdate(l fcLeaf, now fcValue, c1 cty.Value) {
	if r.driver == "" || r.driver == strings.Split(l.path, ".")[0] || r.destroy(r.cur) != nil {
		return
	}
	r.cur = r.none()
	if !r.step(l, "create", now, c1, cty.NilVal, cty.NilVal) {
		return
	}
	for _, d := range fcLeaves(r.res, r.ty) {
		if d.path != r.driver {
			continue
		}
		if v, ok := r.otherValue(d); ok {
			m := c1.AsValueMap()
			m[r.driver] = v
			if c := cty.ObjectVal(m); r.validate(c) == nil {
				// the new value of the other field can be wrong, so an error only counts if a new object can have it
				r.step(l, "update:"+r.driver, fcValue{now.v, "made up"}, c, cty.NilVal, cty.NilVal)
			}
		}
	}
	r.goTo(c1)
}

// allSettings creates the object with as many settings as possible, and checks all of them. After that, it imports the
// object with few settings, and looks for settings that get lost.
func (r *fcRun) allSettings() bool {
	all := &fcRun{fcTarget: r.fcTarget, corpus: r.corpus, kind: "all", base: r.base, cur: r.cur, at: r.at, first: r.first, driver: r.driver, noise: map[string]bool{}}
	defer func() { r.cur, r.why = all.cur, all.why }()
	leaves := fcLeaves(r.res, r.ty)
	// one value for every field that isn't set yet
	type setting struct {
		path  string
		value cty.Value
	}
	add := func(c cty.Value, x setting) (cty.Value, bool) {
		n, ok := (&fcRun{fcTarget: r.fcTarget, corpus: r.corpus, base: c}).with(x.path, x.value)
		if !ok {
			return c, false
		}
		// nothing that is set already may get lost
		for _, l := range leaves {
			if !fcEmpty(fcFirst(c, l.path)) && fcEmpty(fcFirst(n, l.path)) {
				return c, false
			}
		}
		return n, all.validate(n) == nil
	}
	var settings []setting
	full := all.base
	for _, l := range leaves {
		if l.s.WriteOnly || l.s.Deprecated != "" || !fcEmpty(fcFirst(full, l.path)) {
			continue
		}
		tries := all.values(l, 4)
		if a := all.allowed(l); len(a) > 0 {
			tries = a
		}
		for _, v := range tries {
			if v.origin == "other test" && fcUUID.MatchString(fcText(v.v)) {
				continue // an ID that only exists in another test
			}
			c, ok := add(full, setting{l.path, v.v})
			if !ok {
				continue
			}
			if _, err := all.plan(all.none(), c); err == nil {
				full = c
				settings = append(settings, setting{l.path, v.v})
				break
			}
		}
	}
	// if Keycloak refuses the object, half of them may still work
	var grow func(list []setting)
	grow = func(list []setting) {
		if len(list) == 0 || fcLate() {
			return
		}
		before, c := all.base, all.base
		for _, x := range list {
			if n, ok := add(c, x); ok {
				c = n
			}
		}
		// it also has to be possible to delete it, which terraform_deletion_protection prevents
		if all.base = c; all.recreate() && all.destroy(all.cur) == nil {
			all.cur = all.none()
			return
		}
		all.base, all.cur = before, all.none()
		if len(list) > 1 {
			grow(list[:len(list)/2])
			grow(list[len(list)/2:])
		}
	}
	grow(settings)
	if all.cur.state.IsNull() && !all.recreate() {
		return false
	}
	done := all.createWithAll(leaves)
	if imp, ok := r.res.Schema["import"]; ok && imp.Type == schema.TypeBool && done && r.driver != "" {
		all.importWithFewSettings()
	}
	// the same with everything switched on, because some settings only do something then
	on := all.base
	for _, l := range leaves {
		if l.ty != cty.Bool || l.s.WriteOnly || l.s.Deprecated != "" {
			continue
		}
		block := ""
		if i := strings.LastIndex(l.path, "."); i > 0 {
			block = l.path[:i]
		}
		if block != "" && fcEmpty(fcFirst(on, block)) {
			continue
		}
		if c, ok := fcSet(all.corpus, on, "", strings.Split(l.path, "."), cty.True); ok && all.validate(c) == nil {
			if _, err := all.plan(all.none(), c); err == nil {
				on = c
			}
		}
	}
	if done && !on.RawEquals(all.base) {
		before := all.base
		all.base = on
		all.createWithAll(leaves)
		all.base = before
	}
	return done
}

// createWithAll creates the object with its base configuration, and checks all fields at once.
func (r *fcRun) createWithAll(leaves []fcLeaf) bool {
	if !r.cur.state.IsNull() {
		if err := r.destroy(r.cur); err != nil {
			return false
		}
		r.cur = r.none()
	}
	created := false
	for _, l := range leaves {
		if l.s.WriteOnly || fcEmpty(fcFirst(r.base, l.path)) {
			continue
		}
		if !created {
			if created = r.step(l, "create", fcValue{fcFirst(r.base, l.path), "object"}, r.base, cty.NilVal, cty.NilVal); !created {
				return false
			}
			continue
		}
		// the same object, seen from the other fields
		s := fcStep{Resource: r.typ, Field: l.path, Flags: l.flags(), Test: r.test, Base: r.kind, Action: "create", Origin: "object",
			Before: "none", Config: fcTextAt(r.base, l.path), Plan: fcTextAt(r.base, l.path), After: fcTextAt(r.cur.state, l.path),
			World: r.world, Now: fcWriteConfig(r.base, cty.NilVal)}
		if p, err := r.plan(r.cur, r.base); err == nil {
			if n := fcTextAt(p.state, l.path); n != s.After {
				s.Next = n
			}
		}
		fcEmit(s)
	}
	return created
}

func (r *fcRun) importWithFewSettings() {
	out := fcStep{Resource: r.typ, Field: "*", Test: r.test, Base: "all", Action: "import-update", Before: "none", Key: r.driver,
		World: r.world, Takeover: fcWriteConfig(r.base, cty.NilVal)}
	var driver fcLeaf
	for _, l := range fcLeaves(r.res, r.ty) {
		if l.path == r.driver {
			driver = l
		}
	}
	fail := func(stage string, err error) {
		out.Stage, out.Error = stage, err.Error()
		fcEmit(out)
	}
	few, ok := r.fewest()
	if !ok || !r.recreate() {
		fail("setup", fmt.Errorf("the object can't be created again: %v", r.why))
		return
	}
	m := few.AsValueMap()
	real, before := r.cur, r.settings(r.cur)
	i := r.importing(few)
	o, err := i.change(i.none(), i.base)
	if err != nil {
		fail("import", err)
		return
	}
	i.cur = o
	v, ok := i.otherValue(driver)
	if !ok {
		fail("setup", errors.New("no other value for "+r.driver))
		return
	}
	out.Was = fcWriteConfig(i.base, cty.NilVal)
	m["import"], m[r.driver] = cty.True, v
	out.Now = fcWriteConfig(cty.ObjectVal(m), cty.NilVal)
	if o, err = i.change(i.cur, cty.ObjectVal(m)); err != nil {
		fail("apply", err)
		return
	}
	after := i.settings(o)
	configured := map[string]bool{}
	for _, c := range m {
		for _, s := range fcStrings(c) {
			b, _ := json.Marshal(s)
			configured[string(b)] = true
		}
		configured[fcText(c)] = true
	}
	for k, x := range before {
		// the paths of requests can contain names
		if y, ok := after[k]; (!ok || x != y) && !configured[y] && x != `""` && x != "[]" {
			if y == "" {
				y = "nothing"
			}
			_, name, _ := strings.Cut(k, " .")
			out.Lost = append(out.Lost, name+": "+x+" -> "+y)
		}
	}
	sort.Strings(out.Lost)
	fcEmit(out)
	r.cur = real
}

// secret sets a write-only field together with its version. Keycloak doesn't return secrets, so this only looks at the requests.
func (r *fcRun) secret(l fcLeaf) bool {
	version := l.path + "_version"
	found := false
	for _, x := range fcLeaves(r.res, r.ty) {
		found = found || x.path == version
	}
	if !found {
		return false
	}
	own := fcFirst(r.base, l.path)
	config := func(value, ver cty.Value) cty.Value {
		c, _ := fcSet(r.corpus, r.base, "", strings.Split(l.path, "."), value)
		c, _ = fcSet(r.corpus, c, "", strings.Split(version, "."), ver)
		return c
	}
	value := func(n int) cty.Value {
		// made-up certificates and keys don't work
		if strings.Contains(l.path, "certificate") || strings.Contains(l.path, "private_key") {
			return own
		}
		return cty.StringVal(fmt.Sprintf("check-secret-%d", n))
	}
	unknown := cty.UnknownVal(cty.String)
	ok := true
	for i, x := range []struct {
		action                 string
		version                string
		lateValue, lateVersion bool
	}{
		{"secret-set", "v0", false, false},
		{"secret-change", "v1", false, false},
		{"secret-late", "v2", true, false},
		{"secret-late-version", "v3", false, true},
		{"secret-late-both", "v4", true, true},
	} {
		v, ver := value(i), cty.StringVal(x.version)
		late := cty.NilVal
		if x.lateValue || x.lateVersion {
			lv, lver := v, ver
			if x.lateValue {
				lv = unknown
			}
			if x.lateVersion {
				lver = unknown
			}
			late = config(lv, lver)
		}
		ok = r.step(l, x.action, fcValue{v, "made up"}, config(v, ver), late, cty.NilVal) && ok
	}
	return ok
}
