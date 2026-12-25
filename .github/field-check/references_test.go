package provider

import (
	"slices"
	"strings"
	"sync"

	"github.com/hashicorp/go-cty/cty"
)

// fcKnown is an object that a test has created.
type fcKnown struct {
	*fcTarget
	config cty.Value
	cur    fcObject
}

var fcReferences sync.Map // the references that were checked, so that each one is checked once

// fcCheckReferences changes objects that others refer to. A computed value of the other object can contain a value of the changed one,
// such as the path of a group, which contains the name of its parent. The plan of the other object has to show that.
func fcCheckReferences(objects []*fcKnown, sources []fcSource) {
	parts := fcParts()
	for i, x := range objects {
		if p, ok := parts[x.typ]; parts != nil && (!ok || p.index > 0) || fcLate() {
			continue
		}
		for _, y := range objects {
			if x == y || !slices.Contains(fcStrings(x.config), fcAttribute(y.cur.state, "id")) {
				continue
			}
			for _, l := range fcLeaves(y.res, y.ty) {
				if l.ty != cty.String || strings.Contains(l.path, ".") || l.s.ForceNew || l.s.WriteOnly {
					continue
				}
				if fields := x.computedFrom(y.config.GetAttr(l.path)); len(fields) > 0 {
					if _, done := fcReferences.LoadOrStore(x.typ+" "+y.typ+" "+l.path, true); !done {
						x.world = fcWriteWorld(objects[:i], sources)
						x.changeReferenced(y, l, fields)
					}
				}
			}
		}
	}
}

// computedFrom returns the fields that contain a text that isn't in the configuration of the object.
func (x *fcKnown) computedFrom(v cty.Value) []string {
	if !v.IsKnown() || v.IsNull() || len(v.AsString()) < 4 {
		return nil
	}
	contains := func(s string) bool { return strings.Contains(s, v.AsString()) }
	if slices.ContainsFunc(fcStrings(x.config), contains) {
		return nil
	}
	var out []string
	for k, a := range x.cur.state.AsValueMap() {
		if slices.ContainsFunc(fcStrings(a), contains) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// changeReferenced changes a field of y, and compares the plan of x with what Keycloak has afterwards.
func (x *fcKnown) changeReferenced(y *fcKnown, l fcLeaf, fields []string) {
	m := y.config.AsValueMap()
	m[l.path] = cty.StringVal(m[l.path].AsString() + "-renamed")
	changed := cty.ObjectVal(m)
	if y.validate(changed) != nil {
		return
	}
	// like Terraform: plan both, then apply the first one, plan the second one again, and apply it
	py, err := y.plan(y.cur, changed)
	if err != nil || py.replace {
		return
	}
	first, err := x.plan(x.cur, x.config)
	if err != nil {
		return
	}
	defer func() {
		if o, err := y.change(y.cur, y.config); err == nil {
			y.cur = o
		}
		if o, _, err := x.read(x.cur); err == nil {
			x.cur = o
		}
	}()
	o, _, err := y.apply(y.cur, py.state, py.private, changed)
	if err != nil {
		return
	}
	y.cur = o
	before := x.cur
	if !first.state.RawEquals(before.state) {
		if p, err := x.plan(before, x.config); err == nil {
			if o, _, err := x.apply(before, p.state, p.private, x.config); err == nil {
				x.cur = o
			}
		}
	}
	if o, _, err = x.read(x.cur); err != nil || o.state.IsNull() {
		return
	}
	x.cur = o
	for _, k := range fields {
		fcEmit(fcStep{Resource: x.typ, Field: k, Test: x.test, Base: "test", Action: "reference", Key: y.typ + "." + l.path, Origin: "object",
			World: x.world, Was: fcWriteConfig(x.config, cty.NilVal), Now: fcWriteConfig(x.config, cty.NilVal), Changed: fcAttribute(y.cur.state, "id"),
			Before: fcTextAt(y.config, l.path), Config: fcTextAt(changed, l.path), Plan: fcTextAt(first.state, k), After: fcTextAt(o.state, k)})
	}
}

// fcOtherReferences returns values that refer to other existing objects than v: if v is the ID of a client, the IDs of the other clients.
func fcOtherReferences(known []*fcKnown, v cty.Value) []cty.Value {
	if !v.IsWhollyKnown() || v.IsNull() {
		return nil
	}
	other := func(text string) []cty.Value {
		var out []cty.Value
		for _, y := range known {
			if y.typ == "keycloak_realm" {
				continue // everything that the object refers to is in the same realm
			}
			for _, k := range fcReferenceFields {
				if fcAttribute(y.cur.state, k) != text {
					continue
				}
				for _, z := range known {
					if o := fcAttribute(z.cur.state, k); z.typ == y.typ && o != "" && o != text && fcRealm(z.config) == fcRealm(y.config) {
						out = append(out, cty.StringVal(o))
					}
				}
				if len(out) > 0 {
					return out
				}
			}
		}
		return nil
	}
	if v.Type() == cty.String {
		return other(v.AsString())
	}
	if !fcIsList(v.Type()) || v.Type().ElementType() != cty.String {
		return nil
	}
	now := fcStrings(v)
	for _, text := range now {
		var elements []cty.Value
		for _, o := range other(text) {
			if !slices.Contains(now, o.AsString()) {
				elements = append(elements, o)
			}
		}
		if len(elements) > 0 {
			return []cty.Value{fcList(v.Type(), elements)}
		}
	}
	return nil
}

func fcRefersTo(v cty.Value, y *fcKnown) bool {
	return slices.ContainsFunc(fcReferenceFields, func(k string) bool {
		text := fcAttribute(y.cur.state, k)
		return text != "" && slices.Contains(fcStrings(v), text)
	})
}

// fcReferenceFields are the fields that other resources can refer to.
var fcReferenceFields = []string{"id", "resource_server_id", "alias", "name", "client_id", "path", "username", "service_account_user_id"}

func fcRealm(config cty.Value) string {
	return fcAttribute(config, "realm_id") + fcAttribute(config, "realm")
}

func fcAttribute(state cty.Value, k string) string {
	if state.IsNull() || !state.Type().HasAttribute(k) {
		return ""
	}
	if v := state.GetAttr(k); v.Type() == cty.String && v.IsKnown() && !v.IsNull() {
		return v.AsString()
	}
	return ""
}
