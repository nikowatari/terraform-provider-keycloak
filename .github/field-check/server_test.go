package provider

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/go-cty/cty"
	ctyjson "github.com/hashicorp/go-cty/cty/json"
	"github.com/hashicorp/terraform-plugin-go/tfprotov5"
)

// The check doesn't have a list of resources. It hooks into the acceptance tests of the provider, and uses the objects
// that they create. FIELD_CHECK selects what the hook does:
//
//	record  write the configuration of every created or updated object to FIELD_CHECK_CORPUS/<resource>.jsonl
//	check   change the fields of created objects, and write what happened to FIELD_CHECK_OUT
var fcMode = os.Getenv("FIELD_CHECK")

func init() {
	if fcMode != "record" && fcMode != "check" {
		return
	}
	// this file is compiled after provider_test.go, so its init function has run already
	original := testAccProtoV5ProviderFactories["keycloak"]
	testAccProtoV5ProviderFactories = map[string]func() (tfprotov5.ProviderServer, error){
		"keycloak": func() (tfprotov5.ProviderServer, error) {
			s, err := original()
			test := fcTestName()
			fcFileMu.Lock()
			defer fcFileMu.Unlock()
			fcRuns[test]++
			return &fcServer{ProviderServer: s, test: test, run: fcRuns[test], siblings: map[string][]cty.Value{}}, err
		},
	}
	client := keycloakClient.GetHttpClient()
	client.Transport = &fcTransport{client.Transport}
}

// fcServer is the provider for one run of Terraform.
type fcServer struct {
	tfprotov5.ProviderServer
	test     string
	run      int // number of the Terraform run in this test
	mu       sync.Mutex
	siblings map[string][]cty.Value // configurations of all objects that were created in this run, by resource
	objects  []*fcKnown             // all objects that were created in this run
}

var fcRuns = map[string]int{}

var fcTestFunc = regexp.MustCompile(`/provider\.(Test\w+)`)

// fcTestName finds the test that runs in this goroutine.
func fcTestName() string {
	pc := make([]uintptr, 64)
	frames := runtime.CallersFrames(pc[:runtime.Callers(1, pc)])
	for {
		f, more := frames.Next()
		if m := fcTestFunc.FindStringSubmatch(f.Function); m != nil {
			return m[1]
		}
		if !more {
			return ""
		}
	}
}

func (s *fcServer) ApplyResourceChange(ctx context.Context, req *tfprotov5.ApplyResourceChangeRequest) (*tfprotov5.ApplyResourceChangeResponse, error) {
	resp, err := s.ProviderServer.ApplyResourceChange(ctx, req)
	res, ok := testAccProvider.ResourcesMap[req.TypeName]
	if err != nil || !ok || fcDiagnostics(resp.Diagnostics) != nil {
		return resp, err
	}
	ty := res.CoreConfigSchema().ImpliedType()
	config, state := fcDecode(req.Config, ty), fcDecode(resp.NewState, ty)
	if config.IsNull() || state.IsNull() || !config.IsWhollyKnown() {
		return resp, err
	}
	if ty.HasAttribute("import") && !fcEmpty(config.GetAttr("import")) {
		return resp, err // the check imports objects itself
	}
	created := fcDecode(req.PriorState, ty).IsNull()
	if fcMode == "record" {
		s.record(req.TypeName, created, config, ty)
		if created {
			s.mu.Lock()
			s.know(req.TypeName, config, fcObject{state, resp.Private})
			s.mu.Unlock()
		}
	} else if created {
		s.mu.Lock()
		s.siblings[req.TypeName] = append(s.siblings[req.TypeName], config)
		siblings := append([]cty.Value{}, s.siblings[req.TypeName]...)
		known := append([]*fcKnown{}, s.objects...)
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.know(req.TypeName, config, fcObject{fcDecode(resp.NewState, ty), resp.Private})
			// nothing else is going on once all objects exist
			if len(s.objects) == fcCreated()[fmt.Sprint(s.test, "/", s.run)] {
				fcCheckReferences(s.objects, fcSourcesOf(s.test))
			}
		}()
		// if there are several objects, use the last one, so that there are other values for references
		if n := fcLoadCorpus(req.TypeName, ty).created[fmt.Sprint(s.test, "/", s.run)]; len(siblings) < n {
			return resp, err
		}
		o := &fcTarget{s: s.ProviderServer, typ: req.TypeName, res: res, ty: ty, test: s.test, siblings: siblings, known: known, world: fcWriteWorld(known, fcSourcesOf(s.test))}
		if cur, ok := fcCheckObject(o, config, fcObject{state, resp.Private}); ok {
			resp.NewState, resp.Private = fcEncode(cur.state, ty), cur.private
		}
	}
	return resp, err
}

func (s *fcServer) know(typ string, config cty.Value, o fcObject) {
	res := testAccProvider.ResourcesMap[typ]
	t := &fcTarget{s: s.ProviderServer, typ: typ, res: res, ty: res.CoreConfigSchema().ImpliedType(), test: s.test}
	s.objects = append(s.objects, &fcKnown{t, config, o})
}

// fcEntry is one line of the corpus.
type fcEntry struct {
	Test    string          `json:"test"`
	Run     int             `json:"run"`
	Created bool            `json:"created"`
	Config  json.RawMessage `json:"config"`
	Set     []string        `json:"set"`     // the fields that have a value
	Changes []string        `json:"changes"` // the fields for which the test also has another valid value
	Refers  []string        `json:"refers"`  // the fields that refer to another object
}

var (
	fcFileMu   sync.Mutex
	fcRecorded = map[string]bool{}
	fcBefore   = map[string][]cty.Value{} // the configurations that a test used until now, by test and resource
)

func (s *fcServer) record(typ string, created bool, config cty.Value, ty cty.Type) {
	b, err := ctyjson.Marshal(config, ty)
	if err != nil {
		return
	}
	e := fcEntry{Test: s.test, Run: s.run, Created: created, Config: b}
	s.mu.Lock()
	known := append([]*fcKnown{}, s.objects...)
	s.mu.Unlock()
	fcFileMu.Lock()
	defer fcFileMu.Unlock()
	before := fcBefore[s.test+" "+typ]
	fcBefore[s.test+" "+typ] = append(before, config)
	for _, l := range fcLeaves(testAccProvider.ResourcesMap[typ], ty) {
		v := fcFirst(config, l.path)
		if fcEmpty(v) {
			continue
		}
		e.Set = append(e.Set, l.path)
		if slices.ContainsFunc(known, func(y *fcKnown) bool { return y.typ != "keycloak_realm" && fcRefersTo(v, y) }) {
			e.Refers = append(e.Refers, l.path)
		}
		if len(fcOtherReferences(known, v)) > 0 || slices.ContainsFunc(before, func(c cty.Value) bool { o := fcFirst(c, l.path); return !fcEmpty(o) && !fcSame(o, v) }) {
			e.Changes = append(e.Changes, l.path)
		}
	}
	key := fmt.Sprintf("%s %s %d %t %x", typ, s.test, s.run, created, sha1.Sum(b))
	if !fcRecorded[key] {
		fcRecorded[key] = true
		fcAppend(filepath.Join(os.Getenv("FIELD_CHECK_CORPUS"), typ+".jsonl"), e)
	}
}

func fcAppend(file string, v interface{}) {
	f, err := os.OpenFile(file, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		panic(err)
	}
}

// fcCorpus has all recorded configurations of a resource.
type fcCorpus struct {
	configs []cty.Value
	tests   []string        // the test of each configuration
	created map[string]int  // number of created objects, by test and run
	set     map[string]bool // fields that have a value in a created object
	changes map[string]bool // fields for which a test has two valid values, such as references to two other objects
}

var fcCorpora sync.Map

func fcLoadCorpus(typ string, ty cty.Type) *fcCorpus {
	if c, ok := fcCorpora.Load(typ); ok {
		return c.(*fcCorpus)
	}
	c := &fcCorpus{created: map[string]int{}, set: map[string]bool{}, changes: map[string]bool{}}
	if f, err := os.Open(filepath.Join(os.Getenv("FIELD_CHECK_CORPUS"), typ+".jsonl")); err == nil {
		defer f.Close()
		var entries []fcEntry
		lines := bufio.NewScanner(f)
		lines.Buffer(nil, 1<<24)
		for lines.Scan() {
			var e fcEntry
			if json.Unmarshal(lines.Bytes(), &e) == nil {
				entries = append(entries, e)
			}
		}
		// the tests run in parallel, so the order in the file is random
		sort.SliceStable(entries, func(i, j int) bool {
			a, b := entries[i], entries[j]
			return a.Test < b.Test || a.Test == b.Test && a.Run < b.Run
		})
		for _, e := range entries {
			if v, err := ctyjson.Unmarshal(e.Config, ty); err == nil {
				c.configs = append(c.configs, v)
				c.tests = append(c.tests, e.Test)
			}
			if e.Created {
				c.created[fmt.Sprint(e.Test, "/", e.Run)]++
				for _, path := range e.Set {
					c.set[path] = true
				}
			}
			for _, path := range e.Changes {
				c.changes[path] = true
			}
		}
	}
	fcCorpora.Store(typ, c)
	return c
}

// fcCreated has the number of objects that each run of a test creates.
var fcCreated = sync.OnceValue(func() map[string]int {
	out := map[string]int{}
	for typ, res := range testAccProvider.ResourcesMap {
		for k, n := range fcLoadCorpus(typ, res.CoreConfigSchema().ImpliedType()).created {
			out[k] += n
		}
	}
	return out
})

// fcRequests collects the requests of one operation.
type fcRequests struct {
	mu        sync.Mutex
	bodies    []string          // bodies of the requests that write something
	responses map[string][]byte // responses to the ones that read something, by path
	status    int               // last error
	created   []string          // URLs of new objects
}

type fcRequestsKey struct{}

// fcLogin is the authorization header of the last request that created something.
var fcLogin atomic.Value

type fcTransport struct{ next http.RoundTripper }

func (t *fcTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r, ok := req.Context().Value(fcRequestsKey{}).(*fcRequests)
	if !ok {
		return t.next.RoundTrip(req)
	}
	var body []byte
	if req.Body != nil {
		var err error
		if body, err = io.ReadAll(req.Body); err != nil {
			return nil, err
		}
		req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	resp, err := t.next.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusUnauthorized {
		r.status = resp.StatusCode
	}
	if req.Method != http.MethodGet {
		r.bodies = append(r.bodies, string(body))
		if l := resp.Header.Get("Location"); l != "" && resp.StatusCode == http.StatusCreated {
			r.created = append(r.created, l)
			fcLogin.Store(req.Header.Get("Authorization"))
		}
	} else if resp.StatusCode == http.StatusOK && strings.Contains(resp.Header.Get("Content-Type"), "json") {
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return nil, err
		}
		resp.Body = io.NopCloser(bytes.NewReader(b))
		r.responses[req.URL.RequestURI()] = b
	}
	return resp, nil
}

// fcPart is the part of a resource's fields that this run checks, from FIELD_CHECK_ONLY="keycloak_realm:0/3 keycloak_role:0/1".
type fcPart struct{ index, count int }

func fcParts() map[string]fcPart {
	only := os.Getenv("FIELD_CHECK_ONLY")
	if only == "" {
		return nil
	}
	out := map[string]fcPart{}
	for _, x := range strings.Fields(only) {
		p := fcPart{0, 1}
		name, rest, _ := strings.Cut(x, ":")
		if a, b, ok := strings.Cut(rest, "/"); ok {
			p.index, _ = strconv.Atoi(a)
			p.count, _ = strconv.Atoi(b)
		}
		out[name] = p
	}
	return out
}

// fcPlanned says which test checks which field of a resource, so that every run does the same. Without FIELD_CHECK_PLAN,
// the first object that has a value for a field is used.
var fcPlanned = func() map[string]map[string]string {
	b, err := os.ReadFile(os.Getenv("FIELD_CHECK_PLAN"))
	if err != nil {
		return nil
	}
	var out map[string]map[string]string
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	return out
}()

// fcDeadline stops the check early enough to write a report. Fields that are left are reported as not checked.
var fcDeadline = func() time.Time {
	m, err := strconv.Atoi(os.Getenv("FIELD_CHECK_MINUTES"))
	if err != nil {
		m = 40
	}
	return time.Now().Add(time.Duration(m) * time.Minute)
}()

// TestFieldCheckList writes all fields of all resources to FIELD_CHECK_FIELDS.
func TestFieldCheckList(t *testing.T) {
	file := os.Getenv("FIELD_CHECK_FIELDS")
	if file == "" {
		t.Skip("FIELD_CHECK_FIELDS isn't set")
	}
	for name, res := range testAccProvider.ResourcesMap {
		for _, l := range fcLeaves(res, res.CoreConfigSchema().ImpliedType()) {
			f := map[string]interface{}{"resource": name, "field": l.path, "flags": l.flags()}
			if l.s.Default != nil {
				f["default"] = fmt.Sprintf("%#v", l.s.Default)
			}
			fcAppend(file, f)
		}
	}
}
