package network

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TheSlopMachine/llm-router/internal/adapters/generic"
	"github.com/TheSlopMachine/llm-router/internal/models"
	"github.com/TheSlopMachine/llm-router/internal/requestsource"
	"github.com/TheSlopMachine/llm-router/internal/services/credential"
	"github.com/TheSlopMachine/llm-router/internal/services/modelinfo"
	"github.com/TheSlopMachine/llm-router/internal/services/provider"
	"github.com/TheSlopMachine/llm-router/internal/testutil"
	"github.com/TheSlopMachine/llm-router/internal/util"
	"github.com/hashicorp/yamux"
)

// peerCall is one request a node's peer handler saw.
type peerCall struct {
	model   string
	grant   *models.Grant
	network bool
}

// testNode is one router of the integration network: its services, an
// optional public listener and the requests its peer API answered.
type testNode struct {
	name      string
	service   *Service
	providers *provider.GormService
	creds     *credential.GormService
	modelInfo *modelinfo.GormService
	server    *httptest.Server
	mutex     sync.Mutex
	calls     []peerCall
	reply     func(w http.ResponseWriter, r *http.Request)
}

func newTestNode(t *testing.T, name string, public bool) *testNode {
	t.Helper()
	database := testutil.SetupTestSQLite(t)
	providers := provider.NewGorm(database)
	providers.RegisterGoAdapter(&generic.Adapter{})
	creds := credential.NewGorm(database, providers)
	modelInfo := modelinfo.NewGorm(database, providers, creds, time.Hour)
	node := &testNode{name: name, providers: providers, creds: creds, modelInfo: modelInfo}
	node.service = New(Dependencies{Database: database, Providers: providers, Credentials: creds, ModelInfo: modelInfo, RouterVersion: "test"})
	node.service.SetPeerHandler(http.HandlerFunc(node.handlePeer))
	if public {
		mux := http.NewServeMux()
		mux.HandleFunc("GET "+LinkPath, node.service.HandleLink)
		node.server = httptest.NewServer(mux)
		t.Cleanup(node.server.Close)
	}
	if err := node.service.Start(context.Background()); err != nil {
		t.Fatalf("start %s: %v", name, err)
	}
	t.Cleanup(node.service.Stop)
	return node
}

func (node *testNode) handlePeer(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Model string `json:"model"`
	}
	raw, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(raw, &body)
	node.mutex.Lock()
	node.calls = append(node.calls, peerCall{model: body.Model, grant: requestsource.PeerGrantFromContext(r.Context()), network: requestsource.RunsForNetwork(r.Context())})
	reply := node.reply
	node.mutex.Unlock()
	if reply != nil {
		reply(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"answered_by":"` + node.name + `"}`))
}

func (node *testNode) callCount() int {
	node.mutex.Lock()
	defer node.mutex.Unlock()
	return len(node.calls)
}

// share creates a custom provider with one key and one cached model and
// shares it with the network.
func (node *testNode) share(t *testing.T, networkID, providerName, modelName string, maxConcurrent int) {
	t.Helper()
	ctx := context.Background()
	instance, err := node.providers.Create(ctx, provider.CreateOptions{Name: providerName, TypeKey: provider.TypeCustom, Config: map[string]any{"base_url": "https://upstream.example/v1"}})
	if err != nil {
		t.Fatalf("create provider on %s: %v", node.name, err)
	}
	if _, err := node.creds.Add(ctx, credential.AddOptions{ProviderID: instance.ID, Label: "key", Data: map[string]any{"api_key": "sk-test-0123456789abcdef0123"}}); err != nil {
		t.Fatalf("add credential on %s: %v", node.name, err)
	}
	if err := node.modelInfo.PutSnapshot(ctx, instance.ID, []models.ModelInfo{{Name: modelName}}, util.Now()); err != nil {
		t.Fatalf("store models on %s: %v", node.name, err)
	}
	if _, err := node.service.CreateShare(ctx, networkID, models.NetworkShareInput{ProviderID: instance.ID, AllModels: true, AllCredentials: true, MaxConcurrent: maxConcurrent}); err != nil {
		t.Fatalf("share on %s: %v", node.name, err)
	}
}

func (node *testNode) memberView(t *testing.T, networkID, nodeID string) models.NetworkMember {
	t.Helper()
	view, err := node.service.Get(context.Background(), networkID)
	if err != nil {
		t.Fatalf("get network on %s: %v", node.name, err)
	}
	for _, member := range view.Members {
		if member.NodeID == nodeID {
			return member
		}
	}
	return models.NetworkMember{}
}

func (node *testNode) nodeID(networkID string) string {
	return node.service.runtime(networkID).identity.NodeID
}

func invite(t *testing.T, node *testNode, networkID string) string {
	t.Helper()
	created, err := node.service.CreateInvite(context.Background(), networkID, models.NetworkInviteInput{SingleUse: true})
	if err != nil {
		t.Fatalf("invite on %s: %v", node.name, err)
	}
	return created.Code
}

func join(t *testing.T, node *testNode, code string) {
	t.Helper()
	if _, err := node.service.Join(context.Background(), models.NetworkJoinInput{Invite: code, NodeName: node.name}); err != nil {
		t.Fatalf("join %s: %v", node.name, err)
	}
}

func setAddress(t *testing.T, node *testNode, networkID string) {
	t.Helper()
	address := node.server.URL
	if _, err := node.service.Update(context.Background(), networkID, models.NetworkUpdateInput{PublicAddress: &address}); err != nil {
		t.Fatalf("set address on %s: %v", node.name, err)
	}
}

// buildNetwork joins two reachable and two outbound-only nodes.
func buildNetwork(t *testing.T) (string, []*testNode) {
	t.Helper()
	first := newTestNode(t, "alpha", true)
	second := newTestNode(t, "beta", true)
	third := newTestNode(t, "gamma", false)
	fourth := newTestNode(t, "delta", false)
	created, err := first.service.Create(context.Background(), models.NetworkCreateInput{Name: "Lab", NodeName: "alpha"})
	if err != nil {
		t.Fatalf("create network: %v", err)
	}
	networkID := created.ID
	setAddress(t, first, networkID)
	join(t, second, invite(t, first, networkID))
	setAddress(t, second, networkID)
	join(t, third, invite(t, first, networkID))
	join(t, fourth, invite(t, second, networkID))
	nodes := []*testNode{first, second, third, fourth}
	testutil.Eventually(t, 60*time.Second, func() bool {
		for _, node := range nodes {
			view, err := node.service.Get(context.Background(), networkID)
			if err != nil || len(view.Members) != 4 {
				return false
			}
			for _, member := range view.Members {
				if member.Connection == "offline" {
					return false
				}
			}
		}
		return true
	}, "every node sees four connected members")
	return networkID, nodes
}

func dispatchOnce(t *testing.T, origin *testNode, networkID, catalogKey, modelName string) (Target, error) {
	t.Helper()
	providerID := origin.service.runtime(networkID).providerID
	var chosen Target
	err := origin.service.Dispatch(context.Background(), providerID, catalogKey, modelName, func(ctx context.Context, target Target) (Next, error) {
		chosen = target
		request, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://peer/v1/chat/completions", strings.NewReader(`{"model":"`+target.ProviderID+"/"+modelName+`"}`))
		if err != nil {
			return Next{}, err
		}
		request.Header.Set(ShareHeader, target.ShareID)
		response, err := target.Client().Do(request)
		if err != nil {
			return Next{Continue: true, Path: true}, err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			mute := time.Second
			if seconds, parseErr := strconv.Atoi(response.Header.Get("Retry-After")); parseErr == nil && seconds > 0 {
				mute = time.Duration(seconds) * time.Second
			}
			return Next{Continue: true, Mute: mute}, &models.ProviderError{StatusCode: response.StatusCode, Code: "peer", Message: response.Status}
		}
		return Next{}, nil
	})
	return chosen, err
}

func TestNetworkRoutesEveryPairing(t *testing.T) {
	networkID, nodes := buildNetwork(t)
	alpha, beta, gamma, delta := nodes[0], nodes[1], nodes[2], nodes[3]
	delta.share(t, networkID, "shared", "model-d", 0)
	beta.share(t, networkID, "beta-only", "model-b", 0)
	testutil.Eventually(t, 30*time.Second, func() bool {
		models, err := gamma.service.Models(networkID)
		return err == nil && len(models) == 2
	}, "the merged catalog reaches the outbound-only node")

	cases := []struct {
		name       string
		origin     *testNode
		executor   *testNode
		catalogKey string
		model      string
	}{
		{"reachable to reachable", alpha, beta, "custom:beta-only", "model-b"},
		{"reachable to outbound only", alpha, delta, "custom:shared", "model-d"},
		{"outbound only to reachable", gamma, beta, "custom:beta-only", "model-b"},
		{"outbound only to outbound only", gamma, delta, "custom:shared", "model-d"},
		{"local offer", delta, delta, "custom:shared", "model-d"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			before := testCase.executor.callCount()
			chosen, err := dispatchOnce(t, testCase.origin, networkID, testCase.catalogKey, testCase.model)
			if err != nil {
				t.Fatalf("dispatch: %v", err)
			}
			if chosen.NodeID != testCase.executor.nodeID(networkID) {
				t.Fatalf("ran on %s, want %s", chosen.NodeID, testCase.executor.name)
			}
			if testCase.executor.callCount() != before+1 {
				t.Fatal("the executor did not answer")
			}
			testCase.executor.mutex.Lock()
			call := testCase.executor.calls[len(testCase.executor.calls)-1]
			testCase.executor.mutex.Unlock()
			if call.grant == nil || call.grant.Subject != models.GrantSubjectNetwork || call.grant.SubjectID != networkID {
				t.Fatalf("grant = %+v, want the network grant", call.grant)
			}
			if !call.network {
				t.Fatal("the peer request does not carry the network execution mark")
			}
			if !call.grant.Rules.AllowsProvider(chosen.ProviderID) || call.grant.Rules.AllowsProvider("custom:other") {
				t.Fatalf("grant rules %+v do not narrow to the shared provider", call.grant.Rules)
			}
		})
	}
	if route := gamma.memberView(t, networkID, delta.nodeID(networkID)); route.Connection != "relayed" {
		t.Fatalf("outbound-only nodes connect %q, want relayed", route.Connection)
	}
}

func TestNetworkFailsOverAndHonorsLimits(t *testing.T) {
	networkID, nodes := buildNetwork(t)
	alpha, beta, gamma := nodes[0], nodes[1], nodes[2]
	alpha.share(t, networkID, "pool", "model", 0)
	beta.share(t, networkID, "pool", "model", 0)
	beta.mutex.Lock()
	beta.reply = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
	}
	beta.mutex.Unlock()
	testutil.Eventually(t, 30*time.Second, func() bool {
		return len(gamma.service.runtime(networkID).candidates("custom:pool", "model")) == 2
	}, "both offers reach the origin")
	for attempt := 0; attempt < 64 && len(gamma.service.runtime(networkID).candidates("custom:pool", "model")) != 1; attempt++ {
		chosen, err := dispatchOnce(t, gamma, networkID, "custom:pool", "model")
		if err != nil {
			t.Fatalf("dispatch: %v", err)
		}
		if chosen.NodeID != alpha.nodeID(networkID) {
			t.Fatalf("ran on %s, want the node with free limits", chosen.NodeID)
		}
	}
	if candidates := gamma.service.runtime(networkID).candidates("custom:pool", "model"); len(candidates) != 1 {
		t.Fatalf("candidates = %d, want the rate-limited offer muted", len(candidates))
	}
	if beta.callCount() != 1 {
		t.Fatalf("beta calls = %d, want 1", beta.callCount())
	}
	for range 4 {
		chosen, err := dispatchOnce(t, gamma, networkID, "custom:pool", "model")
		if err != nil {
			t.Fatalf("dispatch after mute: %v", err)
		}
		if chosen.NodeID != alpha.nodeID(networkID) {
			t.Fatalf("ran on %s, want alpha", chosen.NodeID)
		}
	}
	if beta.callCount() != 1 {
		t.Fatalf("beta calls after mute = %d, want 1", beta.callCount())
	}
}

func TestNetworkConcurrencyLimit(t *testing.T) {
	networkID, nodes := buildNetwork(t)
	alpha, gamma := nodes[0], nodes[2]
	release := make(chan struct{})
	alpha.mutex.Lock()
	alpha.reply = func(w http.ResponseWriter, _ *http.Request) {
		<-release
		w.WriteHeader(http.StatusOK)
	}
	alpha.mutex.Unlock()
	alpha.share(t, networkID, "limited", "model", 1)
	testutil.Eventually(t, 30*time.Second, func() bool {
		return len(gamma.service.runtime(networkID).candidates("custom:limited", "model")) == 1
	}, "the limited offer reaches the origin")
	done := make(chan error, 1)
	go func() {
		_, err := dispatchOnce(t, gamma, networkID, "custom:limited", "model")
		done <- err
	}()
	testutil.Eventually(t, 10*time.Second, func() bool { return alpha.callCount() == 1 }, "the first request runs")
	_, err := dispatchOnce(t, gamma, networkID, "custom:limited", "model")
	if err == nil {
		t.Fatal("a second request passes a limit of one")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("first request: %v", err)
	}
}

func TestNetworkRemovalAndLeave(t *testing.T) {
	networkID, nodes := buildNetwork(t)
	alpha, beta, delta := nodes[0], nodes[1], nodes[3]
	deltaID := delta.nodeID(networkID)
	if err := alpha.service.RemoveMember(context.Background(), networkID, deltaID); err != nil {
		t.Fatalf("remove: %v", err)
	}
	testutil.Eventually(t, 30*time.Second, func() bool { return delta.service.runtime(networkID).isRemoved() }, "the removed node learns it")
	testutil.Eventually(t, 30*time.Second, func() bool {
		view, err := beta.service.Get(context.Background(), networkID)
		return err == nil && len(view.Members) == 3
	}, "members drop the removed node")
	if _, err := delta.service.CreateInvite(context.Background(), networkID, models.NetworkInviteInput{}); err == nil {
		t.Fatal("a removed node can still invite")
	}
	betaID := beta.nodeID(networkID)
	if err := beta.service.Leave(context.Background(), networkID); err != nil {
		t.Fatalf("leave: %v", err)
	}
	testutil.Eventually(t, 30*time.Second, func() bool {
		view, err := alpha.service.Get(context.Background(), networkID)
		if err != nil {
			return false
		}
		for _, member := range view.Members {
			if member.NodeID == betaID {
				return false
			}
		}
		return true
	}, "members drop the node that left")
	if _, err := beta.providers.Get(context.Background(), provider.NetworkProviderID("lab")); err == nil {
		t.Fatal("leaving keeps the network provider")
	}
}

func TestNetworkInviteSingleUse(t *testing.T) {
	first := newTestNode(t, "alpha", true)
	second := newTestNode(t, "beta", false)
	third := newTestNode(t, "gamma", false)
	created, err := first.service.Create(context.Background(), models.NetworkCreateInput{Name: "Lab"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	setAddress(t, first, created.ID)
	code := invite(t, first, created.ID)
	join(t, second, code)
	if _, err := third.service.Join(context.Background(), models.NetworkJoinInput{Invite: code}); err == nil {
		t.Fatal("a single-use invite admits twice")
	}
}

func TestUpdatePublishesAddressBeforeJoin(t *testing.T) {
	alpha := newTestNode(t, "alpha", true)
	beta := newTestNode(t, "beta", false)
	created, err := alpha.service.Create(context.Background(), models.NetworkCreateInput{Name: "Lab", NodeName: "alpha"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	networkID := created.ID
	setAddress(t, alpha, networkID)
	alphaID := alpha.nodeID(networkID)
	state, ok := alpha.service.runtime(networkID).stateOf(alphaID)
	if !ok || state.Address != alpha.server.URL {
		t.Fatalf("local state address = %q (ok=%v), want %q", state.Address, ok, alpha.server.URL)
	}
	join(t, beta, invite(t, alpha, networkID))
	joinedState, ok := beta.service.runtime(networkID).stateOf(alphaID)
	if !ok || joinedState.Address != alpha.server.URL {
		t.Fatalf("joined peer state address = %q (ok=%v), want %q", joinedState.Address, ok, alpha.server.URL)
	}
}

func TestDialBackoffResetsOnAddressChange(t *testing.T) {
	alpha := newTestNode(t, "alpha", true)
	beta := newTestNode(t, "beta", false)
	created, err := alpha.service.Create(context.Background(), models.NetworkCreateInput{Name: "Lab", NodeName: "alpha"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	networkID := created.ID
	setAddress(t, alpha, networkID)
	join(t, beta, invite(t, alpha, networkID))
	alphaID := alpha.nodeID(networkID)
	testutil.Eventually(t, 10*time.Second, func() bool {
		return beta.memberView(t, networkID, alphaID).Connection == "direct"
	}, "beta connects to alpha")

	mux := http.NewServeMux()
	mux.HandleFunc("GET "+LinkPath, alpha.service.HandleLink)
	secondServer := httptest.NewServer(mux)
	t.Cleanup(secondServer.Close)

	alpha.server.Close()
	betaRuntime := beta.service.runtime(networkID)
	betaRuntime.mutex.RLock()
	currentLink := betaRuntime.links[alphaID]
	betaRuntime.mutex.RUnlock()
	if currentLink != nil {
		currentLink.close()
	}
	testutil.Eventually(t, 5*time.Second, func() bool {
		betaRuntime.mutex.RLock()
		_, linked := betaRuntime.links[alphaID]
		dialing := betaRuntime.dialing[alphaID]
		betaRuntime.mutex.RUnlock()
		return !linked && !dialing
	}, "beta unregisters the closed link")

	betaRuntime.mutex.Lock()
	betaRuntime.dialDelay[alphaID] = redialMaximum
	betaRuntime.nextDial[alphaID] = time.Now().Add(redialMaximum)
	betaRuntime.mutex.Unlock()

	secondAddress := secondServer.URL
	if _, err := alpha.service.Update(context.Background(), networkID, models.NetworkUpdateInput{PublicAddress: &secondAddress}); err != nil {
		t.Fatalf("update address: %v", err)
	}
	alphaRuntime := alpha.service.runtime(networkID)
	alphaRuntime.mutex.RLock()
	signed := alphaRuntime.states[alphaID].signed
	alphaRuntime.mutex.RUnlock()
	if !betaRuntime.applyState(signed, alphaID) {
		t.Fatal("applyState rejected the updated address state")
	}

	testutil.Eventually(t, 5*time.Second, func() bool {
		return beta.memberView(t, networkID, alphaID).Connection == "direct"
	}, "beta reconnects immediately after address change")
}

func TestRegisterReplacesStaleLowerDialLink(t *testing.T) {
	alpha := newTestNode(t, "alpha", false)
	created, err := alpha.service.Create(context.Background(), models.NetworkCreateInput{Name: "Lab", NodeName: "alpha"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	networkRuntime := alpha.service.runtime(created.ID)
	peerID := "zzzzzzzzzzzzzzzzzzzzzzzzzz"
	if networkRuntime.identity.NodeID >= peerID {
		peerID = "zzzzzzzzzzzzzzzzzzzzzzzzzzz"
	}
	lower := min(networkRuntime.identity.NodeID, peerID)
	higher := max(networkRuntime.identity.NodeID, peerID)

	newSession := func() *yamux.Session {
		clientConn, serverConn := net.Pipe()
		t.Cleanup(func() {
			clientConn.Close()
			serverConn.Close()
		})
		session, sessionErr := yamux.Client(clientConn, yamuxConfig())
		if sessionErr != nil {
			t.Fatalf("yamux client: %v", sessionErr)
		}
		t.Cleanup(func() { session.Close() })
		return session
	}

	existing := &link{peerID: peerID, dialedBy: lower, session: newSession(), done: make(chan struct{})}
	higherLink := &link{peerID: peerID, dialedBy: higher, session: newSession(), done: make(chan struct{})}
	replacement := &link{peerID: peerID, dialedBy: lower, session: newSession(), done: make(chan struct{})}

	if !networkRuntime.register(existing) {
		t.Fatal("initial lower-dialed link was rejected")
	}
	if networkRuntime.register(higherLink) {
		t.Fatal("higher-dialed link replaced lower-dialed link")
	}
	networkRuntime.mutex.RLock()
	current := networkRuntime.links[peerID]
	networkRuntime.mutex.RUnlock()
	if current != existing {
		t.Fatal("links map did not keep existing lower-dialed link")
	}
	if !networkRuntime.register(replacement) {
		t.Fatal("fresh lower-dialed link did not replace stale lower-dialed link")
	}
	networkRuntime.mutex.RLock()
	current = networkRuntime.links[peerID]
	networkRuntime.mutex.RUnlock()
	if current != replacement {
		t.Fatal("links map did not store replacement link")
	}
	if !existing.session.IsClosed() {
		t.Fatal("stale lower-dialed session was not closed on replacement")
	}
}
