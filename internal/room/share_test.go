package room

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentfirehose/internal/workspacegraph"
)

// testRoom is a host on a loopback port, with a clock the test moves.
type testRoom struct {
	t      *testing.T
	home   string
	server *server
	http   *httptest.Server
	clock  time.Time

	mu       sync.Mutex
	requests []string // "METHOD path body"
	onPut    func()   // runs once a PUT has been stored

	sentBoards []int // bytes
}

func newRoom(t *testing.T) *testRoom {
	t.Helper()
	r := &testRoom{t: t, home: t.TempDir(), clock: time.Now().Round(0)}
	r.restart()
	r.http = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		req.Body = io.NopCloser(bytes.NewReader(body))
		r.mu.Lock()
		r.requests = append(r.requests, req.Method+" "+req.URL.String()+" "+string(body))
		handler, onPut := r.server.handler(), r.onPut
		r.mu.Unlock()
		out := &countingWriter{ResponseWriter: w}
		handler.ServeHTTP(out, req)
		if req.URL.Path == "/v1/board" {
			r.mu.Lock()
			r.sentBoards = append(r.sentBoards, out.n)
			r.mu.Unlock()
		}
		if req.Method == http.MethodPut && onPut != nil {
			onPut()
		}
	}))
	r.http.TLS = tlsFor(t, testIdentity)
	r.http.StartTLS()
	t.Cleanup(r.http.Close)
	if err := editHost(roomDir(r.home), func(f *hostFile) error {
		f.Addr, f.Identity = r.http.Listener.Addr().String(), testIdentity
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

type countingWriter struct {
	http.ResponseWriter
	n int
}

func (w *countingWriter) Write(b []byte) (int, error) {
	w.n += len(b)
	return w.ResponseWriter.Write(b)
}

var testIdentity = bytes.Repeat([]byte{7}, 32)

func tlsFor(t *testing.T, identity []byte) *tls.Config {
	t.Helper()
	config, err := hostTLS(identity)
	if err != nil {
		t.Fatal(err)
	}
	return config
}

// fakeHost answers with the test identity whatever handler does.
func fakeHost(t *testing.T, handler http.Handler) memberFile {
	t.Helper()
	s := httptest.NewUnstartedServer(handler)
	s.TLS = tlsFor(t, testIdentity)
	s.StartTLS()
	t.Cleanup(s.Close)
	return memberFile{Addr: s.Listener.Addr().String(), Host: hostKey(testIdentity), Key: "test-key"}
}

// restart loses what the host held in memory.
func (r *testRoom) restart() {
	r.server = newServer(roomDir(r.home))
	r.server.now = func() time.Time { return r.clock }
}

func (r *testRoom) invite(name string) (invitation, key string) {
	r.t.Helper()
	out := must(r.t, r.home, "", "invite", name)
	for _, word := range strings.Fields(out) {
		if m, err := parseInvitation(word); err == nil {
			return word, m.Key
		}
	}
	r.t.Fatalf("no invitation in %q", out)
	return "", ""
}

// person joins the room and returns their home directory.
func (r *testRoom) person(name string) string {
	r.t.Helper()
	home := r.t.TempDir()
	text, _ := r.invite(name)
	must(r.t, home, text+"\n", "join")
	return home
}

func (r *testRoom) do(method, path, key, body string) (int, string) {
	r.t.Helper()
	req, err := http.NewRequest(method, r.http.URL+path, strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := newRemote(memberFile{Host: hostKey(testIdentity)}).http.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(data)
}

// held lists "member/project" as one member sees the room.
func (r *testRoom) held(key string) []string {
	r.t.Helper()
	code, body := r.do("GET", "/v1/board", key, "")
	var b Board
	if err := json.Unmarshal([]byte(body), &b); err != nil || code != 200 {
		r.t.Fatalf("board: %d %s", code, body)
	}
	out := []string{}
	for _, m := range b.Members {
		for _, s := range m.Snapshots {
			out = append(out, m.Name+"/"+s.Snapshot.Project)
		}
	}
	return out
}

func as(home, stdin string, args ...string) (string, error) {
	var out bytes.Buffer
	err := Command(Env{Home: home, Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &out}, args)
	return out.String(), err
}

func must(t *testing.T, home, stdin string, args ...string) string {
	t.Helper()
	out, err := as(home, stdin, args...)
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return out
}

// tick is one round of `run` with every repository due.
func (r *runner) tick(ctx context.Context) (problems []string, err error) {
	clear(r.due)
	sending, err := r.send(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range sending {
		problems = append(problems, p)
	}
	more, err := r.fetch(ctx)
	return append(problems, more...), err
}

func tick(t *testing.T, home string) []string {
	t.Helper()
	problems, err := newRunner(Env{Home: home}).tick(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return problems
}

const rootCommit = "0123456789012345678901234567890123456789"

func snapshotJSON(project string) string {
	return fmt.Sprintf(`{"schema_version":1,"project":%q,"root_commit":%q,"worktrees":[]}`, project, rootCommit)
}

func want(t *testing.T, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestHostKnowsOnlyInvitedKeys(t *testing.T) {
	t.Parallel()
	r := newRoom(t)
	_, sam := r.invite("sam")
	_, alex := r.invite("alex")
	for _, key := range []string{"", "wrong", strings.Repeat("A", 43), hashKey(sam)} {
		for _, req := range [][2]string{{"GET", "/v1/board"}, {"PUT", "/v1/snapshot"}, {"DELETE", "/v1/snapshots"}} {
			if code, body := r.do(req[0], req[1], key, snapshotJSON("p")); code != 401 || strings.Contains(body, "sam") {
				t.Errorf("%v with key %q: %d %s", req, key, code, body)
			}
		}
	}
	for _, key := range []string{sam, alex} {
		if code, body := r.do("PUT", "/v1/snapshot", key, snapshotJSON("p")); code != 204 {
			t.Fatalf("put: %d %s", code, body)
		}
	}
	// One member cannot remove or replace another's data.
	r.do("DELETE", "/v1/snapshots", alex, "")
	want(t, r.held(sam), []string{"sam/p"})

	must(t, r.home, "", "revoke", "sam")
	if code, _ := r.do("GET", "/v1/board", sam, ""); code != 401 {
		t.Errorf("revoked key still works: %d", code)
	}
	want(t, r.held(alex), []string{})
	want(t, len(r.server.held), 0) // not merely left out of the board
	// The name can be used again and starts empty.
	r.invite("sam")
	want(t, r.held(alex), []string{})

	data, err := os.ReadFile(filepath.Join(roomDir(r.home), hostPath))
	if err != nil || strings.Contains(string(data), alex) {
		t.Errorf("the host stores a usable key: %v\n%s", err, data)
	}
}

// A key revoked while its request is being read must not leave data behind.
func TestRevocationWinsOverAnUploadInFlight(t *testing.T) {
	t.Parallel()
	r := newRoom(t)
	_, sam := r.invite("sam")
	_, alex := r.invite("alex")
	body := &hookReader{Reader: strings.NewReader(snapshotJSON("p")), hook: func() { must(t, r.home, "", "revoke", "sam") }}
	req := httptest.NewRequest("PUT", "http://127.0.0.1:1/v1/snapshot", body)
	req.RemoteAddr = "127.0.0.1:2"
	req.Header.Set("Authorization", "Bearer "+sam)
	rec := httptest.NewRecorder()
	r.server.handler().ServeHTTP(rec, req)
	want(t, rec.Code, 401)
	want(t, r.held(alex), []string{})
}

type hookReader struct {
	io.Reader
	hook func()
	once sync.Once
}

func (h *hookReader) Read(p []byte) (int, error) { h.once.Do(h.hook); return h.Reader.Read(p) }

func TestHostRefusesBrowsersAndOtherNetworks(t *testing.T) {
	t.Parallel()
	r := newRoom(t)
	_, key := r.invite("sam")
	for name, c := range map[string]struct {
		host, from, origin string
		code               int
	}{
		"tailscale":       {"100.70.1.2:4518", "100.70.3.4:5", "", 200},
		"tailscale IPv6":  {"[fd7a:115c:a1e0::1]:4518", "[fd7a:115c:a1e0::2]:5", "", 200},
		"mapped address":  {"100.70.1.2:4518", "[::ffff:100.70.3.4]:5", "", 200},
		"web page":        {"127.0.0.1:4518", "127.0.0.1:5", "http://127.0.0.1:4518", 403},
		"rebound name":    {"evil.example:4518", "127.0.0.1:5", "", 403},
		"localhost name":  {"localhost:4518", "127.0.0.1:5", "", 403},
		"local network":   {"100.70.1.2:4518", "192.168.1.9:5", "", 403},
		"public internet": {"100.70.1.2:4518", "203.0.113.9:5", "", 403},
	} {
		req := httptest.NewRequest("GET", "http://"+c.host+"/v1/board", nil)
		req.RemoteAddr = c.from
		req.Header.Set("Authorization", "Bearer "+key)
		if c.origin != "" {
			req.Header.Set("Origin", c.origin)
		}
		rec := httptest.NewRecorder()
		r.server.handler().ServeHTTP(rec, req)
		if rec.Code != c.code {
			t.Errorf("%s: %d, want %d", name, rec.Code, c.code)
		}
	}
}

func TestHostRefusesWhatASnapshotIsNot(t *testing.T) {
	t.Parallel()
	r := newRoom(t)
	_, key := r.invite("sam")
	worktree := func(fields string) string {
		return `{"schema_version":1,"project":"p","root_commit":"` + rootCommit + `","worktrees":[{"files":[],"files_total":0,"committed_known":true,"agents_known":false,` + fields + `}]}`
	}
	for name, c := range map[string]struct {
		body string
		code int
	}{
		"valid":             {worktree(`"head":"` + strings.Repeat("a", 40) + `"`), 204},
		"empty":             {"", 400},
		"another name":      {strings.Replace(snapshotJSON("p"), "{", `{"member":"alex",`, 1), 400},
		"no repository":     {`{"schema_version":1,"project":"p","worktrees":[]}`, 400},
		"extra field":       {worktree(`"summary":"prompt text"`), 400},
		"two at once":       {snapshotJSON("p") + snapshotJSON("q"), 400},
		"newer version":     {strings.Replace(snapshotJSON("p"), ":1", ":2", 1), 400},
		"grows when resent": {strings.Replace(worktree(`"branch":"b"`), `"files":[],"files_total":0`, `"files":[`+strings.Repeat(`{"path":"`+strings.Repeat("<", 900)+`","status":"M","uncommitted":true},`, 400)+`{"path":"a","status":"M","uncommitted":true}],"files_total":401`, 1), 413},
		"project name":      {snapshotJSON("Not/OK"), 400},
		"option as commit":  {worktree(`"head":"--output=/tmp/x"`), 400},
		"option as base":    {worktree(`"base":"-x"`), 400},
		"escape in branch":  {worktree(`"branch":"a\u001b[2J"`), 400},
		"path like source":  {worktree(`"agents":[{"source":"/Users/x","last_activity":"2026-12-24T00:00:00Z"}]`), 400},
		"escape in path":    {strings.Replace(worktree(`"branch":"b"`), `"files":[],"files_total":0`, `"files":[{"path":"a\u202eb","status":"M","uncommitted":true}],"files_total":1`, 1), 400},
		"free text status":  {strings.Replace(worktree(`"branch":"b"`), `"files":[],"files_total":0`, `"files":[{"path":"a","status":"hello","uncommitted":true}],"files_total":1`, 1), 400},
		"too large":         {`{"project":"` + strings.Repeat("a", maxSnapshot) + `"}`, 413},
		"too many worktree": {strings.Replace(snapshotJSON("p"), "[]", "["+strings.Repeat(`{},`, maxWorktrees)+"{}]", 1), 400},
	} {
		if code, body := r.do("PUT", "/v1/snapshot", key, c.body); code != c.code {
			t.Errorf("%s: %d %s, want %d", name, code, body, c.code)
		}
	}
	for i := range maxProjects - 1 {
		r.do("PUT", "/v1/snapshot", key, snapshotJSON(fmt.Sprint("p", i)))
	}
	if code, _ := r.do("PUT", "/v1/snapshot", key, snapshotJSON("one-more")); code != 507 {
		t.Errorf("unbounded projects: %d", code)
	}
	if code, _ := r.do("PUT", "/v1/snapshot", key, snapshotJSON("p")); code != 204 {
		t.Errorf("a full member cannot update: %d", code)
	}
}

func TestHostKeepsASleepersWorkForThreeDays(t *testing.T) {
	t.Parallel()
	r := newRoom(t)
	_, sam := r.invite("sam")
	r.do("PUT", "/v1/snapshot", sam, snapshotJSON("p"))
	r.clock = r.clock.Add(keepFor)
	_, body := r.do("GET", "/v1/board", sam, "")
	if !strings.Contains(body, `"age_seconds":259200`) {
		t.Errorf("age missing: %s", body)
	}
	r.clock = r.clock.Add(time.Second)
	want(t, r.held(sam), []string{})
}

func TestAMemberListThatCannotBeReadAdmitsNobody(t *testing.T) {
	t.Parallel()
	r := newRoom(t)
	_, sam := r.invite("sam")
	write(t, roomDir(r.home), hostPath, "{broken")
	if code, body := r.do("GET", "/v1/board", sam, ""); code != 500 || strings.Contains(body, r.home) {
		t.Errorf("%d %s", code, body)
	}
}

func TestInviteLimits(t *testing.T) {
	t.Parallel()
	if _, err := as(t.TempDir(), "", "invite", "sam"); err == nil {
		t.Error("invited to a room without an address")
	}
	r := newRoom(t)
	for i := range maxMembers {
		r.invite(fmt.Sprint("m", i))
	}
	for _, args := range [][]string{{"invite", "one-more"}, {"invite", "m1"}, {"invite", "Bad Name"}, {"invite"}, {"revoke", "nobody"}} {
		if out, err := as(r.home, "", args...); err == nil {
			t.Errorf("%v: %s", args, out)
		}
	}
	if out := must(t, r.home, "", "members"); !strings.Contains(out, "8 members") || !strings.Contains(out, "m7, invited") {
		t.Error(out)
	}
}

func TestOnlyLoopbackAndTailscaleAddresses(t *testing.T) {
	t.Parallel()
	for addr, ok := range map[string]bool{
		"127.0.0.1:4518": true, "[::1]:4518": true, "100.64.0.1:4518": true, "100.127.255.254:1": true, "[fd7a:115c:a1e0::5]:4518": true,
		"0.0.0.0:4518": false, "[::]:4518": false, ":4518": false, "100.128.0.1:4518": false, "100.63.0.1:4518": false, "192.168.1.2:4518": false,
		"10.0.0.1:4518": false, "8.8.8.8:4518": false, "[fd00::1]:4518": false, "localhost:4518": false, "host.tail1.ts.net:4518": false, "100.64.0.1": false, "": false,
	} {
		if _, err := roomAddr(addr); (err == nil) != ok {
			t.Errorf("roomAddr(%q) = %v", addr, err)
		}
		if ok {
			continue
		}
		key := strings.Repeat("k", 43)
		if _, err := parseInvitation(memberFile{Addr: addr, Key: key, Host: key}.invitation()); err == nil {
			t.Errorf("invitation to %q accepted", addr)
		}
		if _, err := as(t.TempDir(), "", "host", "--addr", addr); addr != "" && err == nil {
			t.Errorf("hosted on %q", addr)
		}
		if _, err := newRemote(memberFile{Addr: addr}).call(t.Context(), "GET", "/v1/board", nil); err == nil || strings.Contains(err.Error(), "cannot reach") {
			t.Errorf("dialled %q: %v", addr, err)
		}
	}
	key := strings.Repeat("k", 43)
	both := key + "." + key
	if _, err := parseInvitation(" https://127.0.0.1:1/#" + both + "\n"); err != nil {
		t.Error(err)
	}
	for _, bad := range []string{"", "hello", "http://127.0.0.1:1/#" + both, "https://127.0.0.1:1/", "https://127.0.0.1:1/#" + key, "https://u@127.0.0.1:1/#" + both, "https://127.0.0.1:1/x#" + both} {
		if _, err := parseInvitation(bad); err == nil || strings.Contains(err.Error(), key) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// The key and file names go to the host and nowhere else.
func TestMemberTalksOnlyToTheHost(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("redirect followed") }))
	defer elsewhere.Close()
	m := fakeHost(t, http.RedirectHandler(elsewhere.URL, http.StatusTemporaryRedirect))
	if _, err := newRemote(m).board(t.Context()); err == nil || !strings.Contains(err.Error(), "307") {
		t.Errorf("err = %v", err)
	}
	if newRemote(m).http.Transport.(*http.Transport).Proxy != nil {
		t.Error("a proxy could be used")
	}
}

func TestMemberDropsWhatAHostileHostSends(t *testing.T) {
	t.Parallel()
	good := Snapshot{SchemaVersion: 1, Project: "p", RootCommit: rootCommit}
	badHead, badPath := good, good
	badHead.Worktrees = []Worktree{{Head: "--upload-pack=x"}}
	badPath.Worktrees = []Worktree{{Files: []File{{Path: "a\x1b[2J", Status: "M"}}, FilesTotal: 1}}
	data, err := json.Marshal(Board{SchemaVersion: 1, You: "me", Members: []BoardMember{
		{Name: "evil\x1b[2J", Snapshots: []BoardSnapshot{{1, good, ""}}},
		{Name: "sam", Snapshots: []BoardSnapshot{{1, badHead, ""}, {1, badPath, ""}, {-5, good, ""}, {2, good, ""}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	host := fakeHost(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write(data) }))
	b, err := newRemote(host).board(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want(t, b.Members, []BoardMember{{"sam", []BoardSnapshot{{2, good, ""}}}})
}

// Two people, two clones of one repository: the whole point, end to end.
func TestTwoPeopleSeeEachOther(t *testing.T) {
	t.Parallel()
	r := newRoom(t)
	mine := clone(t)
	origin := filepath.Join(filepath.Dir(mine), "origin")
	hers := filepath.Join(t.TempDir(), "another-name")
	git(t, filepath.Dir(hers), "clone", origin, hers)
	nick, sam := r.person("nick"), r.person("sam")

	write(t, mine, "shared.go", "mine\n")
	write(t, mine, "only-mine.go", "secret-content\n")
	write(t, mine, IgnoreFile, "vault/\n"+IgnoreFile+"\n")
	write(t, mine, "vault/secret-name.txt", "x")
	git(t, hers, "checkout", "-b", "fix-login")
	commit(t, hers, "shared.go", "hers\n")

	// Nothing is sent without a yes.
	for _, answer := range []string{"", "\n", "n\n"} {
		if _, err := as(nick, answer, "share", mine); err == nil {
			t.Errorf("shared on %q", answer)
		}
	}
	tick(t, nick)
	_, probe := r.invite("probe")
	want(t, r.held(probe), []string{})

	if out := must(t, nick, "y\n", "share", mine); !strings.Contains(out, "including ones you add later") || !strings.Contains(out, "2 file names") ||
		!strings.Contains(out, "    only-mine.go\n    shared.go\n") || strings.Contains(out, "vault") {
		t.Errorf("share said:\n%s", out)
	}
	must(t, sam, "", "share", "--yes", hers)
	for _, home := range []string{nick, sam, nick} {
		want(t, tick(t, home), []string(nil))
	}
	want(t, r.held(probe), []string{"nick/my-project", "sam/another-name"})

	out := must(t, nick, "", "status")
	if !strings.Contains(out, "sam · fix-login") || !strings.Contains(out, "Also changed by you: shared.go (you: uncommitted on main in My Project)") || strings.Contains(out, "only-mine") {
		t.Errorf("nick sees:\n%s", out)
	}
	if out := must(t, sam, "", "status"); !strings.Contains(out, "nick · main") || !strings.Contains(out, "shared.go (you: committed on fix-login in another-name)") {
		t.Errorf("sam sees:\n%s", out)
	}

	// Everything that was sent: only Snapshots, with nothing private in them.
	for _, request := range r.requests {
		if strings.Contains(request, "secret") || strings.Contains(request, filepath.Dir(mine)) || strings.Contains(request, nick) {
			t.Errorf("private data sent: %s", request)
		}
	}
	state, err := os.ReadFile(filepath.Join(roomDir(nick), statePath))
	if err != nil {
		t.Fatal(err)
	}
	m, err := loadMember(roomDir(nick))
	if err != nil || strings.Contains(string(state), m.Key) {
		t.Errorf("state.json holds the key (%v)", err)
	}
	for _, home := range []string{nick, r.home} {
		files, _ := filepath.Glob(filepath.Join(roomDir(home), "*"))
		for _, f := range files {
			if info, err := os.Stat(f); err != nil || info.Mode().Perm() != 0o600 {
				t.Errorf("%s: %v %v", f, info.Mode(), err)
			}
		}
	}

	// Unsharing and leaving take the data off the host at once.
	must(t, nick, "", "unshare", mine)
	want(t, r.held(probe), []string{"sam/another-name"})
	must(t, sam, "", "leave")
	want(t, r.held(probe), []string{})
	if _, err := newRunner(Env{Home: sam}).tick(t.Context()); !errors.Is(err, errNotJoined) {
		t.Errorf("still running after leaving: %v", err)
	}
}

func sharing(t *testing.T) (r *testRoom, home, repo, probe string) {
	t.Helper()
	r, repo = newRoom(t), clone(t)
	home = r.person("nick")
	write(t, repo, "open.go", "x")
	must(t, home, "", "share", "--yes", "--as", "p", repo)
	_, probe = r.invite("probe")
	return
}

// unshare or leave can run while `run` is sending. The send must not win.
func TestStoppingWinsOverASendInFlight(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"unshare", "leave"} {
		r, home, _, probe := sharing(t)
		r.onPut = func() {
			// The command's own request to the host is lost.
			dir := roomDir(home)
			if command == "leave" {
				forget(dir, memberPath)
				return
			}
			m, _ := loadMember(dir)
			m.Shares = nil
			save(dir, memberPath, m)
		}
		_, err := newRunner(Env{Home: home}).tick(t.Context())
		if err != nil && (command != "leave" || !errors.Is(err, errNotJoined)) {
			t.Errorf("%s: %v", command, err)
		}
		want(t, r.held(probe), []string{})
		if _, err := os.Stat(filepath.Join(roomDir(home), statePath)); command == "leave" && err == nil {
			t.Error("state.json came back after leaving")
		}
	}
}

func TestStoppingWhileTheHostIsAway(t *testing.T) {
	t.Parallel()
	r, home, _, _ := sharing(t)
	tick(t, home)
	r.http.Close()
	if out, err := as(home, "", "unshare", "p"); err == nil || !strings.Contains(err.Error(), "still has the last copy") {
		t.Errorf("unshare: %v %s", err, out)
	}
	if m, _ := loadMember(roomDir(home)); len(m.Shares) != 0 {
		t.Error("still shared")
	}
	if problems := tick(t, home); len(problems) != 1 || !strings.Contains(problems[0], "cannot reach the host") {
		t.Errorf("problems %q", problems)
	}
	if _, err := as(home, "", "leave"); err == nil {
		t.Error("left without telling the host or the user")
	}
	if out := must(t, home, "", "leave", "--force"); !strings.Contains(out, "could not be told") {
		t.Error(out)
	}
}

// The address ranges do not prove who answers. The key in the invitation does,
// and nothing is sent to a machine without it.
func TestMemberSendsNothingToAnotherHost(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	m := fakeHost(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Add(1) }))
	for _, pinned := range []string{"", hostKey(bytes.Repeat([]byte{8}, 32))} {
		m.Host = pinned
		if _, err := newRemote(m).board(t.Context()); !errors.Is(err, errNotTheHost) {
			t.Errorf("pinned %q: %v", pinned, err)
		}
	}
	want(t, asked.Load(), int32(0))
}

// Processes edit these files at the same moment. None may undo another.
func TestConcurrentEditsKeepEveryChange(t *testing.T) {
	t.Parallel()
	r := newRoom(t)
	r.invite("sam")
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() { as(r.home, "", "invite", fmt.Sprint("m", i)) })
	}
	wg.Go(func() { as(r.home, "", "revoke", "sam") })
	wg.Wait()
	file, err := loadHost(roomDir(r.home))
	if err != nil || len(file.Members) != 6 || slices.ContainsFunc(file.Members, func(m member) bool { return m.Name == "sam" }) {
		t.Errorf("%v %+v", err, file.Members)
	}
}

// unshare has to wait for an upload that is under way, so that the host is
// asked to forget after it was told, and not before.
func TestUnshareWaitsForAnUpload(t *testing.T) {
	t.Parallel()
	r, home, _, probe := sharing(t)
	finished := make(chan error, 1)
	r.onPut = func() { // stored, not answered yet
		go func() { _, err := as(home, "", "unshare", "p"); finished <- err }()
		select {
		case err := <-finished:
			t.Error("unshare did not wait")
			finished <- err
		case <-time.After(300 * time.Millisecond):
		}
	}
	run := newRunner(Env{Home: home})
	if _, err := run.send(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	want(t, r.held(probe), []string{}) // without waiting for a fetch
}

// Agreeing to share a repository is not agreeing to whatever is put there next.
func TestAnotherRepositoryAtTheSamePathIsNotShared(t *testing.T) {
	t.Parallel()
	r, home, repo, probe := sharing(t)
	tick(t, home)
	want(t, r.held(probe), []string{"nick/p"})
	if err := os.Rename(repo, repo+"-away"); err != nil {
		t.Fatal(err)
	}
	private := clone(t)
	git(t, private, "commit", "--allow-empty", "-m", "x")
	write(t, filepath.Join(filepath.Dir(private), "origin"), "own.go", "a different first commit")
	git(t, filepath.Join(filepath.Dir(private), "origin"), "add", "-A")
	git(t, filepath.Join(filepath.Dir(private), "origin"), "commit", "--amend", "-m", "another history")
	git(t, private, "fetch", "origin")
	git(t, private, "remote", "set-url", "origin", filepath.Join(filepath.Dir(repo), "origin"))
	write(t, private, "private-name.go", "x")
	if err := os.Rename(private, repo); err != nil {
		t.Fatal(err)
	}
	if p := tick(t, home); len(p) != 1 || !strings.Contains(p[0], "not the repository you agreed to share") {
		t.Errorf("problems %q", p)
	}
	want(t, r.held(probe), []string{})
	for _, request := range r.requests {
		if strings.Contains(request, "private-name") {
			t.Errorf("sent %s", request)
		}
	}
	if out := must(t, home, "", "status"); !strings.Contains(out, "not the repository") {
		t.Error(out)
	}
}

// A private fork begins with the same commit as the project it came from.
func TestAPrivateForkAtTheSamePathIsNotShared(t *testing.T) {
	t.Parallel()
	r, home, repo, probe := sharing(t)
	tick(t, home)
	git(t, repo, "remote", "set-url", "origin", "https://user:secret@example.invalid/private-fork")
	if p := tick(t, home); len(p) != 1 || !strings.Contains(p[0], "not the repository you agreed to share") || strings.Contains(p[0], "secret") {
		t.Errorf("problems %q", p)
	}
	want(t, r.held(probe), []string{})
}

// The host was away when the ignore file broke, and the repository is gone by
// the time it is back. The copy must still go, also after `run` restarts.
func TestAFailedWithdrawalIsRetried(t *testing.T) {
	t.Parallel()
	for _, restarted := range []bool{false, true} {
		r, home, repo, probe := sharing(t)
		run := newRunner(Env{Home: home})
		if _, err := run.tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		write(t, repo, IgnoreFile, "!oops\n")
		if _, err := run.send(t.Context()); err != nil { // and no fetch
			t.Fatal(err)
		}
		clear(run.due)
		if _, err := run.send(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(repo, repo+"-away"); err != nil {
			t.Fatal(err)
		}
		if restarted {
			run = newRunner(Env{Home: home})
		}
		want(t, r.held(probe), []string{"nick/p"})
		if _, err := run.tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		want(t, r.held(probe), []string{})
	}
}

// Ctrl-C lets go of the lock while the host may still be storing the upload.
func TestAnAbandonedUploadIsNotStoredAfterADelete(t *testing.T) {
	t.Parallel()
	r := newRoom(t)
	_, sam := r.invite("sam")
	body := &hookReader{Reader: strings.NewReader(snapshotJSON("p")), hook: func() { r.do("DELETE", "/v1/snapshots?project=p", sam, "") }}
	req := httptest.NewRequest("PUT", "http://127.0.0.1:1/v1/snapshot", body)
	req.RemoteAddr = "127.0.0.1:2"
	req.Header.Set("Authorization", "Bearer "+sam)
	rec := httptest.NewRecorder()
	r.server.handler().ServeHTTP(rec, req)
	want(t, rec.Code, 409)
	want(t, r.held(sam), []string{})
}

func TestOneRunnerAndOneHostAtATime(t *testing.T) {
	t.Parallel()
	r, home, _, _ := sharing(t)
	for name, c := range map[string]struct {
		home string
		args []string
	}{"running": {home, []string{"run"}}, "hosting": {r.home, []string{"host", "--addr", "127.0.0.1:1"}}} {
		unlock, err := lock(roomDir(c.home), name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := as(c.home, "", c.args...); err == nil || !strings.Contains(err.Error(), "already") {
			t.Errorf("%s: %v", name, err)
		}
		unlock()
	}
}

func TestShareNeedsAKnownRepository(t *testing.T) {
	t.Parallel()
	home, dir := newRoom(t).person("nick"), t.TempDir()
	git(t, dir, "init")
	if out, err := as(home, "", "share", "--yes", dir); err == nil || !strings.Contains(err.Error(), "needs an origin") {
		t.Errorf("%v %s", err, out)
	}
}

func TestUnshareFromALinkedWorktree(t *testing.T) {
	t.Parallel()
	r, home, repo, probe := sharing(t)
	tick(t, home)
	must(t, home, "", "unshare", worktree(t, repo, "side", "origin/main"))
	want(t, r.held(probe), []string{})
}

func TestExpiredDataGoesWithoutARequest(t *testing.T) {
	t.Parallel()
	r := newRoom(t)
	_, sam := r.invite("sam")
	r.do("PUT", "/v1/snapshot", sam, snapshotJSON("p"))
	must(t, r.home, "", "revoke", "sam")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go r.server.purgeEvery(ctx, time.Millisecond)
	for range 500 {
		r.server.mu.Lock()
		left := len(r.server.held)
		r.server.mu.Unlock()
		if left == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Error("revoked data stays in memory while nobody asks")
}

func TestStatusForgetsAnExpiredRoom(t *testing.T) {
	t.Parallel()
	_, home, _, _ := sharing(t)
	path := filepath.Join(roomDir(home), statePath)
	if err := save(roomDir(home), statePath, stateFile{FetchedAt: time.Now().Add(-keepFor - time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if out, err := as(home, "", "status"); err == nil {
		t.Errorf("showed an expired room:\n%s", out)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("the expired copy is still on disk")
	}
}

// A broken ignore file no longer says what to hide, so the copy goes too. A
// repository that merely cannot be read keeps its last one.
func TestBrokenIgnoreFileWithdrawsTheRepository(t *testing.T) {
	t.Parallel()
	r, home, repo, probe := sharing(t)
	run := newRunner(Env{Home: home})
	step := func() []string {
		problems, err := run.tick(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return problems
	}
	step()
	write(t, repo, IgnoreFile, "!oops\n")
	if p := step(); len(p) != 1 || !strings.Contains(p[0], "only *, ** and / are supported") {
		t.Errorf("problems %q", p)
	}
	want(t, r.held(probe), []string{})

	write(t, repo, IgnoreFile, "vault/\n")
	step()
	want(t, r.held(probe), []string{"nick/p"})
	if err := os.Rename(repo, repo+"-away"); err != nil {
		t.Fatal(err)
	}
	if p := step(); len(p) != 1 {
		t.Errorf("problems %q", p)
	}
	want(t, r.held(probe), []string{"nick/p"})
}

func TestRunSendsChangesHeartbeatsAndAfterAHostRestart(t *testing.T) {
	t.Parallel()
	r, home, repo, probe := sharing(t)
	run := newRunner(Env{Home: home})
	clock := time.Now().Round(0)
	run.now = func() time.Time { return clock }
	puts := func() (n int) {
		if _, err := run.tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, request := range r.requests {
			if strings.HasPrefix(request, "PUT") {
				n++
			}
		}
		return n
	}
	want(t, puts(), 1)
	want(t, puts(), 1) // unchanged
	write(t, repo, "new.go", "x")
	want(t, puts(), 2) // changed
	clock = clock.Add(heartbeat)
	want(t, puts(), 3) // heartbeat
	r.restart()
	puts() // notices
	want(t, puts(), 4)
	want(t, r.held(probe), []string{"nick/p"})

	must(t, r.home, "", "revoke", "nick")
	if _, err := run.tick(t.Context()); !errors.Is(err, errRevoked) {
		t.Errorf("revoked: %v", err)
	}
	if _, err := as(home, "", "status"); err == nil {
		t.Error("a revoked member still sees the room")
	}
	must(t, home, "", "leave")
}

// boards returns the size of each board the host has sent.
func (r *testRoom) boards() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sentBoards)
}

func TestAnUnchangedSnapshotIsSentOnce(t *testing.T) {
	r, home, repo, _ := sharing(t)
	sam := r.person("sam")
	run := newRunner(Env{Home: sam, Stdout: io.Discard, Stderr: io.Discard})
	seen := func() BoardSnapshot {
		t.Helper()
		if _, err := run.tick(context.Background()); err != nil {
			t.Fatal(err)
		}
		var state stateFile
		if err := load(roomDir(sam), statePath, &state); err != nil {
			t.Fatal(err)
		}
		for _, m := range state.Board.Members {
			if len(m.Snapshots) == 1 {
				return m.Snapshots[0]
			}
		}
		t.Fatalf("no snapshot in %+v", state.Board)
		return BoardSnapshot{}
	}
	tick(t, home)
	first := seen()
	again := seen()
	want(t, again.Snapshot, first.Snapshot)
	sizes := r.boards()
	if full, short := sizes[len(sizes)-2], sizes[len(sizes)-1]; short >= full || short > 300 {
		t.Errorf("the unchanged board took %d bytes after %d", short, full)
	}

	// A sleeping owner ages, although nothing else about the snapshot changes.
	r.clock = r.clock.Add(10 * time.Minute)
	want(t, seen().AgeSeconds >= 600, true)
	// A heartbeat with the same content makes it young again.
	tick(t, home)
	want(t, seen().AgeSeconds, int64(0))

	write(t, repo, "changed-again.txt", "x")
	tick(t, home)
	want(t, strings.Contains(fmt.Sprint(seen().Snapshot), "changed-again.txt"), true)

	// The host forgets everything when it restarts, and gets the same again.
	r.restart()
	tick(t, home)
	want(t, strings.Contains(fmt.Sprint(seen().Snapshot), "changed-again.txt"), true)
}

func TestAHostCannotOmitWhatWasNeverSent(t *testing.T) {
	m := fakeHost(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"schema_version":1,"you":"nick","members":[{"name":"sam","snapshots":[{"age_seconds":1,"id":"00"}]}]}`)
	}))
	b, err := newRemote(m).board(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want(t, len(b.Members[0].Snapshots), 0)
}

func TestRunRestsAfterASlowRead(t *testing.T) {
	t.Parallel()
	want(t, rest(0), checkEvery)
	want(t, rest(5*time.Second), 45*time.Second)
	want(t, rest(time.Minute), longestRest)
	if longestRest+previewTimeout > staleAfter {
		t.Error("a slow repository looks like one nobody updates")
	}
	_, home, _, _ := sharing(t)
	r := newRunner(Env{Home: home})
	if _, err := r.send(t.Context()); err != nil {
		t.Fatal(err)
	}
	first := r.due["p"]
	if _, err := r.send(t.Context()); err != nil || !r.due["p"].Equal(first) {
		t.Errorf("read again before it was due (%v)", err)
	}
}

func TestHostSaysWhenAFirewallIsInTheWay(t *testing.T) {
	t.Parallel()
	// Accepts connections and never answers, as the macOS firewall does.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var out bytes.Buffer
	warnIfBlocked(t.Context(), &out, memberFile{Addr: l.Addr().String()})
	if !strings.Contains(out.String(), "allow incoming connections") {
		t.Errorf("said %q", out.String())
	}
	out.Reset()
	warnIfBlocked(t.Context(), &out, memberFile{Addr: newRoom(t).http.Listener.Addr().String(), Host: hostKey(testIdentity)})
	want(t, out.String(), "")
}

func TestShareRefusesNameClashes(t *testing.T) {
	t.Parallel()
	_, home, repo, _ := sharing(t)
	other := clone(t)
	for _, args := range [][]string{{"share", "--yes", repo}, {"share", "--yes", "--as", "p", other}, {"unshare", other}} {
		if out, err := as(home, "", args...); err == nil {
			t.Errorf("%v: %s", args, out)
		}
	}
	// The key never belongs on a command line.
	if _, err := as(t.TempDir(), "", "join", "http://127.0.0.1:1/#"+strings.Repeat("k", 43)); err == nil || strings.Contains(err.Error(), "kkk") {
		t.Errorf("join with an argument: %v", err)
	}
	if _, err := as(home, "", "join"); err == nil || !strings.Contains(err.Error(), "already in the room") {
		t.Errorf("joined twice: %v", err)
	}
}

func TestOthersGoByFirstCommitAndAge(t *testing.T) {
	t.Parallel()
	now := time.Now()
	row := func(name, root string, age time.Duration) BoardMember {
		return BoardMember{name, []BoardSnapshot{{int64(age.Seconds()), Snapshot{RootCommit: root, Partial: name == "broken"}, ""}}}
	}
	state := stateFile{now, Board{You: "me", Members: []BoardMember{
		row("me", "a", 0), row("same", "a", 0), row("other", "b", 0), row("unknown", "", 0), row("expired", "a", keepFor+time.Minute), row("broken", "a", time.Hour),
	}}}
	peers, _, err := others(t.Context(), workspacegraph.UnmergedRepo{RootCommit: "a"}, state, now)
	if err != nil {
		t.Fatal(err)
	}
	want(t, peers, []peer{{member: "same"}, {member: "broken", age: time.Hour, incomplete: true}})
	if peers, _, _ := others(t.Context(), workspacegraph.UnmergedRepo{}, state, now); len(peers) != 0 {
		t.Errorf("an unknown repository matched %+v", peers)
	}
}

func TestStatusTextStatesItsLimits(t *testing.T) {
	t.Parallel()
	now := time.Now()
	hit := func(n int) (out []shared) {
		for i := range n {
			out = append(out, shared{fmt.Sprintf("f%d.go", i), 1, []yours{{"b in wt", false}}})
		}
		return
	}
	rows := []theirs{
		{peer: peer{member: "sam"}, overlaps: hit(shownFiles + 2), worktree: Worktree{
			Branch: "fix", CommittedKnown: true, Agents: []Agent{{"claude-code", now.Add(-4 * time.Minute)}, {"codex", now.Add(time.Hour)}}}},
		{peer: peer{member: "alex"}},
	}
	peers := []peer{{"sam", 3 * time.Hour, 1, false, now.Add(-50 * time.Hour)}, {"alex", 0, 1, true, now}, {"kim", 0, 0, false, time.Time{}}, {"lee", 2 * time.Hour, 0, true, now}}
	text := statusText("p", peers, rows, 1, now.Add(-30*time.Hour), now, false)
	for _, part := range []string{"sam · fix · claude-code active 4 min ago · codex active under a minute ago\n",
		"Last heard from sam 3 h ago", "sam last ran git fetch 2 days ago", "You last ran git fetch 30 h ago", "Some of alex's files", "kim has no unmerged work", "Some of lee's files", "Last heard from lee 2 h ago", "1 worktree of yours could not",
		"f0.go (you: committed on b in wt)", "... and 2 more files", "1 worktree from others"} {
		if !strings.Contains(text, part) {
			t.Errorf("lacks %q:\n%s", part, text)
		}
	}
	if long := statusText("p", peers, rows, 0, now, now, true); !strings.Contains(long, "f6.go") || !strings.Contains(long, "alex · unnamed branch") {
		t.Errorf("long:\n%s", long)
	}
}

// Changing this list changes what members see of each other.
func TestBoardHoldsOnlyTheseFields(t *testing.T) {
	t.Parallel()
	want(t, keys(reflect.TypeOf(Board{}), "")[:4], []string{"schema_version", "you", "members.name", "members.snapshots.age_seconds"})
	var rest []string
	all := keys(reflect.TypeOf(Board{}), "")
	want(t, all[len(all)-1], "members.snapshots.id")
	for _, k := range all[4 : len(all)-1] {
		rest = append(rest, strings.TrimPrefix(k, "members.snapshots.snapshot."))
	}
	if !slices.Equal(rest, keys(reflect.TypeOf(Snapshot{}), "")) {
		t.Errorf("board adds %q", rest)
	}
}

func TestSnapshotAlwaysFitsInOneRequest(t *testing.T) {
	t.Parallel()
	repo := workspacegraph.UnmergedRepo{RootCommit: rootCommit}
	for w := range maxWorktrees {
		tree := workspacegraph.UnmergedWorktree{Root: fmt.Sprint("/", w), Branch: "b", CommittedKnown: true}
		for f := range maxFiles {
			tree.Files = append(tree.Files, workspacegraph.UnmergedFile{Path: fmt.Sprintf("%s%d", strings.Repeat("d/", 100), f), Status: "M"})
		}
		repo.Worktrees = append(repo.Worktrees, tree)
	}
	s, err := newSnapshot(repo, "p", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(s)
	if len(data) > maxSnapshot || len(s.Worktrees) != maxWorktrees || len(s.Worktrees[0].Files) == 0 || !s.Worktrees[0].Partial {
		t.Errorf("%d bytes, %d worktrees", len(data), len(s.Worktrees))
	}
	if err := s.check(); err != nil {
		t.Errorf("our own snapshot is refused: %v", err)
	}
}

// The real listener, not only the handler.
func TestHostServesAndStops(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	addr, err := roomAddr("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ready, done := make(chan string, 1), make(chan error, 1)
	go func() { done <- newServer(t.TempDir()).serve(ctx, addr, testIdentity, func(a string) { ready <- a }) }()
	bound := <-ready
	if _, err := newRemote(memberFile{Addr: bound, Host: hostKey(testIdentity)}).board(ctx); !errors.Is(err, errRevoked) {
		t.Errorf("err = %v", err)
	}
	// Nothing is answered in the clear.
	if resp, err := http.Get("http://" + bound + "/v1/board"); err == nil && resp.StatusCode != 400 {
		t.Errorf("plain HTTP answered %d", resp.StatusCode)
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
}
