package provider

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"slices"
	"sync"

	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/terraform-plugin-go/tfprotov5"
)

// reproduce.py makes an example with real Terraform from every finding. For that, each step refers to complete configurations by their
// hash. Every configuration is written once.

var fcWritten sync.Map

func fcWrite(v interface{}) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	hash := fmt.Sprintf("%x", sha1.Sum(b))[:16]
	if _, done := fcWritten.LoadOrStore(hash, true); !done {
		fcAppendOut(map[string]interface{}{"hash": hash, "content": v})
	}
	return hash
}

// fcWriteConfig writes a configuration. Values that aren't known yet in late are marked.
func fcWriteConfig(config, late cty.Value) string {
	if config == cty.NilVal || config.IsNull() {
		return ""
	}
	return fcWrite(fcPlain(config, late))
}

func fcPlain(v, late cty.Value) interface{} {
	if late != cty.NilVal && !late.IsKnown() {
		return map[string]interface{}{"__late__": fcPlain(v, cty.NilVal)}
	}
	if !v.IsKnown() || v.IsNull() {
		return nil
	}
	if late != cty.NilVal && late.IsNull() {
		late = cty.NilVal
	}
	ty := v.Type()
	switch {
	case ty == cty.String:
		return v.AsString()
	case ty == cty.Bool:
		return v.True()
	case ty == cty.Number:
		return json.Number(v.AsBigFloat().Text('f', -1))
	case ty.IsObjectType() || ty.IsMapType():
		out := map[string]interface{}{}
		var l map[string]cty.Value
		if late != cty.NilVal {
			l = late.AsValueMap()
		}
		for k, e := range v.AsValueMap() {
			if x := fcPlain(e, l[k]); x != nil {
				out[k] = x
			}
		}
		return out
	}
	out := []interface{}{}
	var l []cty.Value
	if late != cty.NilVal {
		l = late.AsValueSlice()
	}
	for i, e := range v.AsValueSlice() {
		switch {
		case l == nil:
			out = append(out, fcPlain(e, cty.NilVal))
		case e.Type() == cty.String:
			// the order in a set can differ, so look for the element
			known := cty.UnknownVal(cty.String)
			for _, x := range l {
				if x.IsKnown() && x.RawEquals(e) {
					known = x
				}
			}
			out = append(out, fcPlain(e, known))
		case i < len(l):
			out = append(out, fcPlain(e, l[i]))
		}
	}
	return out
}

// fcSource is a data source that a test has read.
type fcSource struct {
	typ           string
	config, state cty.Value
}

// fcSources has the data sources of each test. Terraform usually reads them for the plan, which is another run than the apply.
var fcSources = map[string][]fcSource{}

func fcSourcesOf(test string) []fcSource {
	fcFileMu.Lock()
	defer fcFileMu.Unlock()
	return append([]fcSource{}, fcSources[test]...)
}

func (s *fcServer) ReadDataSource(ctx context.Context, req *tfprotov5.ReadDataSourceRequest) (*tfprotov5.ReadDataSourceResponse, error) {
	resp, err := s.ProviderServer.ReadDataSource(ctx, req)
	res, ok := testAccProvider.DataSourcesMap[req.TypeName]
	if err != nil || !ok || fcMode != "check" || fcDiagnostics(resp.Diagnostics) != nil {
		return resp, err
	}
	ty := res.CoreConfigSchema().ImpliedType()
	x := fcSource{req.TypeName, fcDecode(req.Config, ty), fcDecode(resp.State, ty)}
	fcFileMu.Lock()
	defer fcFileMu.Unlock()
	if !slices.ContainsFunc(fcSources[s.test], func(y fcSource) bool { return y.typ == x.typ && y.config.RawEquals(x.config) }) {
		fcSources[s.test] = append(fcSources[s.test], x)
	}
	return resp, err
}

// fcWriteWorld writes everything that an object can refer to.
func fcWriteWorld(known []*fcKnown, sources []fcSource) string {
	type object struct {
		Type   string            `json:"type"`
		Data   bool              `json:"data,omitempty"`
		Config interface{}       `json:"config"`
		Values map[string]string `json:"values"` // values that others can refer to
	}
	values := func(state cty.Value, more ...string) map[string]string {
		out := map[string]string{}
		for _, k := range append(more, fcReferenceFields...) {
			if x := fcAttribute(state, k); x != "" {
				out[k] = x
			}
		}
		return out
	}
	objects := []object{}
	for _, x := range sources {
		o := object{x.typ, true, fcPlain(x.config, cty.NilVal), values(x.state)}
		for _, k := range []string{"organizations_enabled", "admin_permissions_enabled"} {
			if x.state.Type().HasAttribute(k) && !fcEmpty(x.state.GetAttr(k)) {
				o.Values[k] = "true"
			}
		}
		objects = append(objects, o)
	}
	for _, y := range known {
		objects = append(objects, object{y.typ, false, fcPlain(y.config, cty.NilVal), values(y.cur.state)})
	}
	return fcWrite(objects)
}
