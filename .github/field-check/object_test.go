package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/terraform-plugin-go/tfprotov5"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

// fcTarget does with one object what Terraform would do: validate, plan, apply and read.
type fcTarget struct {
	s    tfprotov5.ProviderServer
	typ  string
	res  *schema.Resource
	ty   cty.Type
	test string
	// configurations of all objects of this resource that the test has created together with this one
	siblings []cty.Value
	known    []*fcKnown // all objects that existed in the test before this one
	world    string     // hash of these objects
	created  []string   // URLs of objects that were created here, and not deleted yet
}

type fcObject struct {
	state   cty.Value
	private []byte
}

func fcDiagnostics(ds []*tfprotov5.Diagnostic) error {
	for _, d := range ds {
		if d.Severity == tfprotov5.DiagnosticSeverityError {
			return errors.New(strings.TrimSpace(d.Summary + " " + d.Detail))
		}
	}
	return nil
}

func fcContext() (context.Context, *fcRequests) {
	r := &fcRequests{responses: map[string][]byte{}}
	return context.WithValue(context.Background(), fcRequestsKey{}, r), r
}

func fcRecover(what string, err *error) {
	if r := recover(); r != nil {
		*err = fmt.Errorf("crash in %s: %.300v", what, r)
	}
}

func (t *fcTarget) none() fcObject { return fcObject{state: cty.NullVal(t.ty)} }

func (t *fcTarget) validate(config cty.Value) (err error) {
	defer fcRecover("validate", &err)
	r, err := t.s.ValidateResourceTypeConfig(context.Background(), &tfprotov5.ValidateResourceTypeConfigRequest{
		TypeName: t.typ, Config: fcEncode(config, t.ty),
		ClientCapabilities: &tfprotov5.ValidateResourceTypeConfigClientCapabilities{WriteOnlyAttributesAllowed: true},
	})
	if err != nil {
		return err
	}
	return fcDiagnostics(r.Diagnostics)
}

type fcPlan struct {
	state   cty.Value
	private []byte
	replace bool
}

func (t *fcTarget) plan(prior fcObject, config cty.Value) (p fcPlan, err error) {
	defer fcRecover("plan", &err)
	r, err := t.s.PlanResourceChange(context.Background(), &tfprotov5.PlanResourceChangeRequest{
		TypeName: t.typ, PriorState: fcEncode(prior.state, t.ty), PriorPrivate: prior.private,
		ProposedNewState: fcEncode(fcPropose(t.res.Schema, prior.state, config), t.ty), Config: fcEncode(config, t.ty),
	})
	if err != nil {
		return p, err
	}
	if err := fcDiagnostics(r.Diagnostics); err != nil {
		return p, err
	}
	return fcPlan{fcDecode(r.PlannedState, t.ty), r.PlannedPrivate, len(r.RequiresReplace) > 0}, nil
}

func (t *fcTarget) apply(prior fcObject, planned cty.Value, private []byte, config cty.Value) (o fcObject, req *fcRequests, err error) {
	ctx, req := fcContext()
	o = prior
	defer fcRecover("apply", &err)
	r, err := t.s.ApplyResourceChange(ctx, &tfprotov5.ApplyResourceChangeRequest{
		TypeName: t.typ, PriorState: fcEncode(prior.state, t.ty), PlannedState: fcEncode(planned, t.ty),
		Config: fcEncode(config, t.ty), PlannedPrivate: private,
	})
	t.created = append(t.created, req.created...)
	if err != nil {
		return prior, req, err
	}
	return fcObject{fcDecode(r.NewState, t.ty), r.Private}, req, fcDiagnostics(r.Diagnostics)
}

func (t *fcTarget) read(o fcObject) (n fcObject, req *fcRequests, err error) {
	ctx, req := fcContext()
	n = o
	defer fcRecover("read", &err)
	r, err := t.s.ReadResource(ctx, &tfprotov5.ReadResourceRequest{TypeName: t.typ, CurrentState: fcEncode(o.state, t.ty), Private: o.private})
	if err != nil {
		return o, req, err
	}
	if err := fcDiagnostics(r.Diagnostics); err != nil {
		return o, req, err
	}
	return fcObject{fcDecode(r.NewState, t.ty), r.Private}, req, nil
}

func (t *fcTarget) destroy(o fcObject) error {
	if o.state.IsNull() {
		return nil
	}
	_, _, err := t.apply(o, cty.NullVal(t.ty), o.private, cty.NullVal(t.ty))
	if err == nil {
		t.created = slices.DeleteFunc(t.created, func(url string) bool { return fcBelongsTo(url, o.state) })
	}
	return err
}

// fcBelongsTo tells if the last part of a URL, which is the ID or the name of an object, is in a state.
func fcBelongsTo(url string, state cty.Value) bool {
	id := url[strings.LastIndex(url, "/")+1:]
	return slices.ContainsFunc(fcStrings(state), func(s string) bool { return strings.Contains(s, id) })
}

// cleanUp deletes objects that are left over from failed changes, all but the current one. They would be in the way later,
// because many tests share a realm.
func (t *fcTarget) cleanUp(current cty.Value) {
	var keep []string
	for _, url := range t.created {
		if fcBelongsTo(url, current) {
			keep = append(keep, url)
			continue
		}
		req, err := http.NewRequest(http.MethodDelete, url, nil)
		if err != nil {
			continue
		}
		login, _ := fcLogin.Load().(string)
		req.Header.Set("Authorization", login)
		if resp, err := keycloakClient.GetHttpClient().Do(req); err == nil {
			resp.Body.Close()
		}
	}
	t.created = keep
}

// change plans and applies a configuration, replaces the object if the plan says so, and reads it afterwards.
func (t *fcTarget) change(prior fcObject, config cty.Value) (fcObject, error) {
	p, err := t.plan(prior, config)
	if err != nil {
		return prior, err
	}
	if p.replace && !prior.state.IsNull() {
		if err := t.destroy(prior); err != nil {
			return prior, err
		}
		prior = t.none()
		if p, err = t.plan(prior, config); err != nil {
			return prior, err
		}
	}
	n, _, err := t.apply(prior, p.state, p.private, config)
	if err != nil {
		return n, err
	}
	if n.state.IsNull() {
		return n, errors.New("the object is gone")
	}
	got, _, err := t.read(n)
	if err == nil && got.state.IsNull() {
		err = errors.New("the object is gone")
	}
	return got, err
}

// settings returns everything that Keycloak answers when the provider reads the object, also what the provider doesn't
// know. The keys are "<path of the request> <path in the JSON>".
func (t *fcTarget) settings(o fcObject) map[string]string {
	_, req, err := t.read(o)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	var walk func(key string, v interface{})
	walk = func(key string, v interface{}) {
		switch x := v.(type) {
		case map[string]interface{}:
			for k, e := range x {
				walk(key+"."+k, e)
			}
		case []interface{}:
			var l []string
			for _, e := range x {
				b, _ := json.Marshal(e)
				l = append(l, string(b))
			}
			sort.Strings(l)
			out[key] = "[" + strings.Join(l, ", ") + "]"
		default:
			b, _ := json.Marshal(x)
			out[key] = string(b)
		}
	}
	for path, body := range req.responses {
		var v interface{}
		if json.Unmarshal(body, &v) == nil {
			walk(path+" ", v)
		}
	}
	return out
}
