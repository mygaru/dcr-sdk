package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	base "github.com/mygaru/dcr-sdk/gen/base1"
)

// fakeCloud stands in for the SDK client and records what it was asked.
type fakeCloud struct {
	targetResp *base.TargetResponse
	targetCode base.RPCServerResponseCode
	targetErr  error
	reportCode base.RPCServerResponseCode
	reportErr  error

	targetCalls int
	lastReport  *base.ReportRequest
}

func (f *fakeCloud) Target(*base.TargetRequest) (*base.TargetResponse, base.RPCServerResponseCode, error) {
	f.targetCalls++
	return f.targetResp, f.targetCode, f.targetErr
}

func (f *fakeCloud) Report(req *base.ReportRequest) (base.RPCServerResponseCode, error) {
	f.lastReport = req
	return f.reportCode, f.reportErr
}

func (f *fakeCloud) Touch(*base.TouchRequest) (*base.TouchResponse, base.RPCServerResponseCode, error) {
	return nil, base.RPCServerResponseCode_OK, nil
}

func (f *fakeCloud) Link(*base.LinkRequest) (base.RPCServerResponseCode, error) {
	return base.RPCServerResponseCode_OK, nil
}

func (f *fakeCloud) Ident(*base.IdentRequest) (*base.IdentResponse, base.RPCServerResponseCode, error) {
	return nil, base.RPCServerResponseCode_OK, nil
}

const testToken = "secret-token"

func newTestServer(t *testing.T, cli rpcClient) *httptest.Server {
	t.Helper()
	g := &gateway{cli: cli, profile: "test", token: testToken, logf: t.Logf}
	srv := httptest.NewServer(g.routes())
	t.Cleanup(srv.Close)
	return srv
}

func post(t *testing.T, srv *httptest.Server, path, body string, withToken bool) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if withToken {
		req.Header.Set("Authorization", "Bearer "+testToken)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

func decodeEnvelope(t *testing.T, resp *http.Response) envelope {
	t.Helper()
	var env envelope
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	return env
}

func TestHealthzNeedsNoToken(t *testing.T) {
	srv := newTestServer(t, &fakeCloud{})
	resp, err := srv.Client().Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz status = %d, want 200", resp.StatusCode)
	}
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["profile"] != "test" {
		t.Fatalf("profile = %q, want test", body["profile"])
	}
}

func TestRPCRefusesMissingOrWrongToken(t *testing.T) {
	cli := &fakeCloud{}
	srv := newTestServer(t, cli)

	resp := post(t, srv, "/v1/target", `{}`, false)
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: status = %d, want 401", resp.StatusCode)
	}
	if got := resp.Header.Get("WWW-Authenticate"); got != "Bearer" {
		t.Fatalf("WWW-Authenticate = %q, want Bearer", got)
	}

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/target", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer wrong")
	resp2, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("wrong token: status = %d, want 401", resp2.StatusCode)
	}
	if cli.targetCalls != 0 {
		t.Fatalf("cloud was called %d times without a valid token", cli.targetCalls)
	}
}

func TestTargetAnswersWithCodeAndResponse(t *testing.T) {
	cli := &fakeCloud{
		targetResp: &base.TargetResponse{
			TrackingId: []byte{1, 2, 3},
			StatusCode: base.RPCServerResponseCode_OK,
		},
		targetCode: base.RPCServerResponseCode_OK,
	}
	srv := newTestServer(t, cli)

	body := `{"uids":[{"id":"AQID","type":"DEVICE_ID"}]}`
	resp := post(t, srv, "/v1/target", body, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	env := decodeEnvelope(t, resp)
	if env.Code != "OK" {
		t.Fatalf("code = %q, want OK", env.Code)
	}
	if !strings.Contains(string(env.Response), `"trackingId":"AQID"`) {
		t.Fatalf("response %s does not carry the tracking id as base64", env.Response)
	}
}

func TestOutdatedIsAnAnswerNotAnError(t *testing.T) {
	cli := &fakeCloud{reportCode: base.RPCServerResponseCode_OUTDATED}
	srv := newTestServer(t, cli)

	resp := post(t, srv, "/v1/report", `{"trackingId":"AQID","event":"EVENT_TYPE_BILLING","rules":[{"spa":"x"}]}`, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("OUTDATED: status = %d, want 200 (the code is in the body)", resp.StatusCode)
	}
	if env := decodeEnvelope(t, resp); env.Code != "OUTDATED" {
		t.Fatalf("code = %q, want OUTDATED", env.Code)
	}
}

func TestReportPassesPayerThrough(t *testing.T) {
	cli := &fakeCloud{reportCode: base.RPCServerResponseCode_OK}
	srv := newTestServer(t, cli)

	body := `{"trackingId":"AQID","event":"EVENT_TYPE_BILLING","rules":[{"placement":3,"spa":"spa-1"}]}`
	resp := post(t, srv, "/v1/report", body, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if cli.lastReport == nil || len(cli.lastReport.Rules) != 1 {
		t.Fatal("the report did not reach the cloud with its rule")
	}
	if got := cli.lastReport.Rules[0].GetSpa(); got != "spa-1" {
		t.Fatalf("spa = %q, want spa-1", got)
	}
	if got := cli.lastReport.Rules[0].GetPlacement(); got != 3 {
		t.Fatalf("placement = %d, want 3", got)
	}
}

func TestNetworkErrorIsBadGateway(t *testing.T) {
	cli := &fakeCloud{
		targetCode: base.RPCServerResponseCode_NETWORK_ERROR,
		targetErr:  errors.New("dial timeout"),
	}
	srv := newTestServer(t, cli)

	resp := post(t, srv, "/v1/target", `{}`, true)
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
	env := decodeEnvelope(t, resp)
	if env.Code != "NETWORK_ERROR" || env.Error != "dial timeout" {
		t.Fatalf("envelope = %+v, want NETWORK_ERROR with the SDK error", env)
	}
}

func TestBadJSONNeverReachesTheCloud(t *testing.T) {
	cli := &fakeCloud{}
	srv := newTestServer(t, cli)

	for name, body := range map[string]string{
		"not json":      `{"uids":`,
		"unknown field": `{"noSuchField":1}`,
		"wrong type":    `{"uids":"nope"}`,
	} {
		resp := post(t, srv, "/v1/target", body, true)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", name, resp.StatusCode)
		}
	}
	if cli.targetCalls != 0 {
		t.Fatalf("cloud was called %d times for invalid bodies", cli.targetCalls)
	}
}

func TestBodyLimit(t *testing.T) {
	cli := &fakeCloud{}
	srv := newTestServer(t, cli)

	big := bytes.Repeat([]byte("a"), maxBodyBytes+1)
	resp := post(t, srv, "/v1/target", string(big), true)
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", resp.StatusCode)
	}
}
