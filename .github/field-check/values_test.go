package provider

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/go-cty/cty/msgpack"
	"github.com/hashicorp/terraform-plugin-go/tfprotov5"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

// Helpers for values and schemas. Nothing in here talks to Keycloak.

func fcEncode(v cty.Value, ty cty.Type) *tfprotov5.DynamicValue {
	b, err := msgpack.Marshal(v, ty)
	if err != nil {
		panic(err)
	}
	return &tfprotov5.DynamicValue{MsgPack: b}
}

func fcDecode(d *tfprotov5.DynamicValue, ty cty.Type) cty.Value {
	if d == nil || len(d.MsgPack) == 0 {
		return cty.NullVal(ty)
	}
	v, err := msgpack.Unmarshal(d.MsgPack, ty)
	if err != nil {
		panic(err)
	}
	return v
}

func fcIsBlock(s *schema.Schema) bool {
	_, ok := s.Elem.(*schema.Resource)
	return ok
}

func fcIsList(ty cty.Type) bool { return ty.IsListType() || ty.IsSetType() }

// fcEmpty tells if a value is null or the empty value of its type.
func fcEmpty(v cty.Value) bool {
	if !v.IsKnown() {
		return false
	}
	if v.IsNull() {
		return true
	}
	switch v.Type() {
	case cty.String:
		return v.AsString() == ""
	case cty.Bool:
		return v.False()
	case cty.Number:
		return v.RawEquals(cty.NumberIntVal(0))
	}
	return v.CanIterateElements() && v.LengthInt() == 0
}

func fcZero(ty cty.Type) (cty.Value, bool) {
	switch {
	case ty == cty.String:
		return cty.StringVal(""), true
	case ty == cty.Bool:
		return cty.False, true
	case ty == cty.Number:
		return cty.NumberIntVal(0), true
	case ty.IsMapType():
		return cty.MapValEmpty(ty.ElementType()), true
	case fcIsList(ty):
		return fcList(ty, nil), true
	}
	return cty.NilVal, false
}

func fcList(ty cty.Type, elements []cty.Value) cty.Value {
	switch {
	case ty.IsSetType() && len(elements) == 0:
		return cty.SetValEmpty(ty.ElementType())
	case ty.IsSetType():
		return cty.SetVal(elements)
	case len(elements) == 0:
		return cty.ListValEmpty(ty.ElementType())
	}
	return cty.ListVal(elements)
}

// fcGet returns all values of a path. There is more than one if a block on the way has several elements.
func fcGet(v cty.Value, path string) []cty.Value {
	var walk func(v cty.Value, path []string) []cty.Value
	walk = func(v cty.Value, path []string) []cty.Value {
		if len(path) == 0 || v.IsNull() || !v.IsKnown() {
			return []cty.Value{v}
		}
		if v.Type().IsObjectType() {
			return walk(v.GetAttr(path[0]), path[1:])
		}
		var out []cty.Value
		for _, e := range v.AsValueSlice() {
			out = append(out, walk(e, path)...)
		}
		return out
	}
	return walk(v, strings.Split(path, "."))
}

func fcFirst(v cty.Value, path string) cty.Value {
	if a := fcGet(v, path); len(a) > 0 {
		return a[0]
	}
	return cty.NullVal(cty.String)
}

// fcText writes a value in a short form that doesn't depend on the order of sets. Empty values inside of blocks are left out.
func fcText(v cty.Value) string {
	if !v.IsKnown() {
		return "(late)"
	}
	if v.IsNull() {
		return "null"
	}
	ty := v.Type()
	switch {
	case ty == cty.String:
		return fmt.Sprintf("%q", v.AsString())
	case ty == cty.Bool:
		return fmt.Sprint(v.True())
	case ty == cty.Number:
		return v.AsBigFloat().Text('f', -1)
	case ty.IsMapType() || ty.IsObjectType():
		var l []string
		for k, e := range v.AsValueMap() {
			if ty.IsObjectType() && e.IsKnown() && (e.IsNull() || (e.CanIterateElements() && e.LengthInt() == 0)) {
				continue
			}
			l = append(l, k+" = "+fcText(e))
		}
		sort.Strings(l)
		return "{" + strings.Join(l, ", ") + "}"
	case v.CanIterateElements():
		var l []string
		for _, e := range v.AsValueSlice() {
			l = append(l, fcText(e))
		}
		if ty.IsSetType() {
			sort.Strings(l)
		}
		return "[" + strings.Join(l, ", ") + "]"
	}
	return v.GoString()
}

// fcSame compares two values. Empty values count as the same, because Keycloak doesn't distinguish them.
func fcSame(a, b cty.Value) bool {
	if !a.IsKnown() || !b.IsKnown() {
		return a.IsKnown() == b.IsKnown()
	}
	if fcEmpty(a) || fcEmpty(b) {
		return fcEmpty(a) && fcEmpty(b)
	}
	ty := a.Type()
	switch {
	case ty.IsObjectType():
		x, y := a.AsValueMap(), b.AsValueMap()
		for k, v := range x {
			if !fcSame(v, y[k]) {
				return false
			}
		}
		return true
	case fcIsList(ty) && a.LengthInt() == b.LengthInt():
		x, y := a.AsValueSlice(), b.AsValueSlice()
		for _, l := range [][]cty.Value{x, y} {
			if ty.IsSetType() {
				sort.Slice(l, func(i, j int) bool { return fcText(l[i]) < fcText(l[j]) })
			}
		}
		for i := range x {
			if !fcSame(x[i], y[i]) {
				return false
			}
		}
		return true
	}
	return fcText(a) == fcText(b)
}

func fcTextAt(v cty.Value, path string) string {
	if v == cty.NilVal || (v.IsKnown() && v.IsNull()) {
		return "none"
	}
	var l []string
	for _, x := range fcGet(v, path) {
		l = append(l, fcText(x))
	}
	if len(l) == 0 {
		return "null"
	}
	return strings.Join(l, " ; ")
}

// fcLeaf is one field that can be configured, also in a block, such as "smtp_server.ssl".
type fcLeaf struct {
	path  string
	s     *schema.Schema
	ty    cty.Type
	block bool
}

func (l fcLeaf) flags() string {
	out := ""
	for _, x := range []struct {
		set  bool
		flag string
	}{{l.s.Computed, "C"}, {l.s.DiffSuppressFunc != nil, "S"}, {l.s.Default != nil || l.s.DefaultFunc != nil, "D"}, {l.s.ForceNew, "F"}, {l.s.Required, "R"}, {l.s.WriteOnly, "W"}, {l.block, "B"}, {l.s.Sensitive, "P"}, {l.s.Deprecated != "", "O"}} {
		if x.set {
			out += x.flag
		}
	}
	return out
}

// fcSkipped are fields that say where an object is, not what it is.
var fcSkipped = map[string]bool{"realm_id": true, "realm": true, "realm_internal_id": true, "import": true}

func fcLeaves(res *schema.Resource, ty cty.Type) []fcLeaf {
	var out []fcLeaf
	var walk func(sm map[string]*schema.Schema, ty cty.Type, prefix string)
	walk = func(sm map[string]*schema.Schema, ty cty.Type, prefix string) {
		var names []string
		for k := range ty.AttributeTypes() {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			s := sm[k]
			if s == nil || !(s.Optional || s.Required) || (prefix == "" && fcSkipped[k]) {
				continue
			}
			at := ty.AttributeType(k)
			block := fcIsBlock(s) && fcIsList(at) && at.ElementType().IsObjectType()
			out = append(out, fcLeaf{prefix + k, s, at, block})
			if block {
				walk(s.Elem.(*schema.Resource).Schema, at.ElementType(), prefix+k+".")
			}
		}
	}
	walk(res.Schema, ty, "")
	return out
}

// fcPropose does what Terraform does before it asks for a plan: Computed fields that aren't configured keep their old value.
func fcPropose(sm map[string]*schema.Schema, prior, config cty.Value) cty.Value {
	out := map[string]cty.Value{}
	for n, v := range config.AsValueMap() {
		s := sm[n]
		if v.IsKnown() && v.IsNull() && (n == "id" || (s != nil && s.Computed)) && !prior.IsNull() {
			v = prior.GetAttr(n)
		}
		if s != nil && fcIsBlock(s) && v.IsKnown() && !v.IsNull() && v.Type().IsListType() && v.LengthInt() == 1 && !prior.IsNull() {
			if p := prior.GetAttr(n); !p.IsNull() && p.LengthInt() == 1 {
				v = cty.ListVal([]cty.Value{fcPropose(s.Elem.(*schema.Resource).Schema, p.AsValueSlice()[0], v.AsValueSlice()[0])})
			}
		}
		out[n] = v
	}
	return cty.ObjectVal(out)
}

// fcHints are values for fields where a made-up one can't work.
func fcHints(path string) []string {
	k := path[strings.LastIndex(path, ".")+1:]
	switch {
	case strings.Contains(k, "client_authentication_flow"):
		return []string{"clients"}
	case strings.HasSuffix(k, "_flow_alias") || strings.HasSuffix(k, "_flow"):
		return []string{"first broker login", "registration", "browser", "direct grant"}
	case strings.HasSuffix(k, "_url") || strings.HasSuffix(k, "_uri"):
		return []string{"https://example.com/check-a", "https://example.com/check-b"}
	case strings.HasSuffix(k, "_filter"):
		return []string{"(mail=check-a)", "(mail=check-b)"}
	case strings.HasSuffix(k, "_in_progress"):
		return []string{"true", "user_authenticated"}
	case k == "org_domain":
		return []string{"example.com", "ANY"}
	}
	return nil
}

var (
	fcOneOf  = regexp.MustCompile(`one of:? \[?(.*)`)
	fcQuoted = regexp.MustCompile(`"([^"]*)"`)
)

// fcAllowed reads the allowed values from the error message of a validation.
func fcAllowed(message string) []string {
	m := fcOneOf.FindStringSubmatch(message)
	if m == nil {
		return nil
	}
	list := strings.SplitN(m[1], "]", 2)[0]
	var out []string
	if q := fcQuoted.FindAllStringSubmatch(list, -1); len(q) > 0 {
		for _, x := range q {
			if x[1] != "" {
				out = append(out, x[1])
			}
		}
		return out
	}
	for _, x := range strings.Split(list, ", ") {
		out = append(out, strings.TrimSpace(x))
	}
	return out
}

// fcStrings returns all texts in a value.
func fcStrings(v cty.Value) []string {
	if v == cty.NilVal || !v.IsKnown() || v.IsNull() {
		return nil
	}
	if v.Type() == cty.String {
		return []string{v.AsString()}
	}
	var out []string
	if v.CanIterateElements() {
		for _, e := range v.AsValueSlice() {
			out = append(out, fcStrings(e)...)
		}
	}
	return out
}
