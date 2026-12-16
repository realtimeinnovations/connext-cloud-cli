// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package cli

import (
	"archive/zip"
	"bytes"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/realtimeinnovations/connext-cloud-cli/app"
	"github.com/realtimeinnovations/connext-cloud-cli/auth"
	"github.com/realtimeinnovations/connext-cloud-cli/cloudapi"
	"github.com/realtimeinnovations/connext-cloud-cli/commands"
	"github.com/realtimeinnovations/connext-cloud-cli/config"
	mgcrypto "github.com/realtimeinnovations/connext-cloud-cli/crypto"
	"github.com/realtimeinnovations/connext-cloud-cli/edgeprovision"
	"github.com/realtimeinnovations/connext-cloud-cli/edgesyncagent"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/clierror"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/update"
)

func TestParserShowsGeneratedHelp(t *testing.T) {
	var out bytes.Buffer
	err := Execute(nil, &out, &out, nil)
	if err != nil {
		t.Fatalf("expected nil for no args (root help), got %v", err)
	}
	if !strings.Contains(out.String(), "Connect to Connext Cloud:") ||
		!strings.Contains(out.String(), "Manage Connext Cloud:") ||
		!strings.Contains(out.String(), "Setup:") ||
		!strings.Contains(out.String(), "rticloud [command] [flags]") ||
		!strings.Contains(out.String(), "gateway") ||
		!strings.Contains(out.String(), "databus") ||
		!strings.Contains(out.String(), "update") ||
		!strings.Contains(out.String(), "--version") {
		t.Fatalf("unexpected root help: %s", out.String())
	}
	if strings.Contains(out.String(), "--disable-ssl-verify") {
		t.Fatalf("deprecated disable SSL flag should not be exposed: %s", out.String())
	}
	if strings.Contains(out.String(), "\n  version") {
		t.Fatalf("version should only be exposed as --version: %s", out.String())
	}

	out.Reset()
	err = Execute([]string{"databus"}, &out, &out, nil)
	if err != nil {
		t.Fatalf("expected nil for databus (help), got %v", err)
	}
	if !strings.Contains(out.String(), "Manage Databuses") || !strings.Contains(out.String(), "create") {
		t.Fatalf("unexpected databus help: %s", out.String())
	}

	out.Reset()
	err = Execute([]string{"databus", "create", "--help"}, &out, &out, nil)
	if err != nil {
		t.Fatalf("expected nil for databus create --help, got %v", err)
	}
	if !strings.Contains(out.String(), "--replicas") || !strings.Contains(out.String(), "--observability-service") || !strings.Contains(out.String(), "--non-secure") {
		t.Fatalf("unexpected databus create help: %s", out.String())
	}

	out.Reset()
	err = Execute([]string{"observability", "create", "--help"}, &out, &out, nil)
	if err != nil {
		t.Fatalf("expected nil for observability create --help, got %v", err)
	}
	if !strings.Contains(out.String(), "--network-name") || !strings.Contains(out.String(), "--non-secure") {
		t.Fatalf("unexpected observability create help: %s", out.String())
	}
}

func TestParserUpdateHelp(t *testing.T) {
	var out bytes.Buffer
	err := Execute([]string{"update", "--help"}, &out, &out, nil)
	if err != nil {
		t.Fatalf("expected nil for update --help, got %v", err)
	}
	for _, want := range []string{"Update rticloud", "--check", "--force"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in output: %s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "--yes") {
		t.Fatalf("update help should not expose --yes: %s", out.String())
	}
}

func TestParserUpdateCheck(t *testing.T) {
	var out bytes.Buffer
	runtime := &app.Runtime{Updater: update.New(config.New(filepath.Join(t.TempDir(), "config.json")), &out)}
	runtime.Updater.CurrentVersion = func() string { return "1.2.3" }
	runtime.Updater.Now = func() time.Time { return time.Date(2026, 6, 22, 12, 0, 0, 0, time.UTC) }
	runtime.Updater.HTTPClient = roundTripClient(func(request *http.Request) (*http.Response, error) {
		return stringResponse(http.StatusOK, `{"tag_name":"v1.2.4","html_url":"https://example.test/release"}`), nil
	})
	err := Execute([]string{"update", "--check"}, &out, io.Discard, runtime)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{"Current version: 1.2.3", "Latest version:  1.2.4", "Update available"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in output: %s", want, out.String())
		}
	}
}

func TestParserLoginDeviceFlag(t *testing.T) {
	var out bytes.Buffer
	if err := Execute([]string{"login", "--help"}, &out, io.Discard, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(out.String(), "--device") {
		t.Fatalf("login help missing --device: %s", out.String())
	}
	if strings.Contains(out.String(), "--device-flow") {
		t.Fatalf("login help still includes --device-flow: %s", out.String())
	}
}

func TestParserLoginDeviceRoutesToDeviceLogin(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/api/v1/auth/device":
			_ = json.NewEncoder(writer).Encode(map[string]any{
				"device_code":               "secret-device-code",
				"user_code":                 "ABCD-EFGH",
				"verification_uri":          "https://login.example.test/device",
				"verification_uri_complete": "https://login.example.test/device?user_code=ABCD-EFGH",
				"expires_in":                30,
				"interval":                  1,
			})
		case "/api/v1/auth/device/token":
			_ = json.NewEncoder(writer).Encode(map[string]any{"access_token": "token-value", "expires_in": 3600})
		default:
			t.Fatalf("unexpected path: %s", request.URL.Path)
		}
	}))
	defer server.Close()

	var out bytes.Buffer
	now := time.Date(2026, 7, 3, 12, 0, 0, 0, time.UTC)
	authManager := auth.New(parserAuthConfigProvider{apiHost: server.URL + "/api/v1"}, filepath.Join(t.TempDir(), "credentials.json"))
	authManager.Stdout = &out
	authManager.Now = func() time.Time { return now }
	authManager.Sleep = func(duration time.Duration) { now = now.Add(duration) }
	authManager.OpenBrowser = func(string) error { return nil }
	runtime := &app.Runtime{Auth: authManager}

	if err := Execute([]string{"login", "--device"}, &out, io.Discard, runtime); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	token, err := authManager.GetAccessTokenFromHomeFile()
	if err != nil {
		t.Fatal(err)
	}
	if token != "token-value" {
		t.Fatalf("saved token = %q, want token-value", token)
	}
	if !strings.Contains(out.String(), "ABCD-EFGH") {
		t.Fatalf("device instructions missing user code: %s", out.String())
	}
}

func TestParserPrintAccessToken(t *testing.T) {
	var out bytes.Buffer
	authManager := auth.New(parserAuthConfigProvider{}, filepath.Join(t.TempDir(), "credentials.json"))
	if err := authManager.SaveAccessToken("token-value", 3600); err != nil {
		t.Fatal(err)
	}

	if err := Execute([]string{"print-access-token"}, &out, io.Discard, &app.Runtime{Auth: authManager}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, want := out.String(), "token-value\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestParserPrintAccessTokenRequiresExistingLogin(t *testing.T) {
	var out bytes.Buffer
	authManager := auth.New(parserAuthConfigProvider{}, filepath.Join(t.TempDir(), "credentials.json"))

	err := Execute([]string{"print-access-token"}, &out, io.Discard, &app.Runtime{Auth: authManager})
	if err == nil {
		t.Fatal("expected authentication error")
	}
	if !strings.Contains(err.Error(), "Run 'rticloud login'") {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := out.String(); got != "" {
		t.Fatalf("stdout = %q, want empty", got)
	}
}

func TestParserPrintAccessTokenExchangesAPIKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if got, want := request.URL.Path, "/api/v1/service-accounts/auth/token"; got != want {
			t.Errorf("path = %q, want %q", got, want)
		}
		if got, want := request.Header.Get("X-API-Key"), "service-account-key"; got != want {
			t.Errorf("X-API-Key = %q, want %q", got, want)
		}
		_ = json.NewEncoder(writer).Encode(map[string]any{"access_token": "service-token", "expires_in": 3600})
	}))
	defer server.Close()

	var out bytes.Buffer
	authManager := auth.New(parserAuthConfigProvider{apiHost: server.URL + "/api/v1"}, filepath.Join(t.TempDir(), "credentials.json"))
	authManager.Env = func(name string) string {
		if name == "CONNEXT_CLOUD_API_KEY" {
			return "service-account-key"
		}
		return ""
	}
	if err := Execute([]string{"print-access-token"}, &out, io.Discard, &app.Runtime{Auth: authManager}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got, want := out.String(), "service-token\n"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestParserRejectsUnknownResourceWithoutCommand(t *testing.T) {
	err := Execute([]string{"databu"}, io.Discard, io.Discard, nil)
	if err == nil {
		t.Fatal("expected unsupported resource error")
	}
	if !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("unexpected error: %s", err)
	}
}

func TestParserRejectsVersionCommand(t *testing.T) {
	err := Execute([]string{"version"}, io.Discard, io.Discard, nil)
	if err == nil {
		t.Fatal("expected version command to be unsupported")
	}
	if !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("unexpected error: %s", err)
	}
}

func TestParserVersionFlag(t *testing.T) {
	var out bytes.Buffer
	err := Execute([]string{"--version"}, &out, io.Discard, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(out.String(), "rticloud") {
		t.Fatalf("expected version output, got: %s", out.String())
	}
}

func TestParserRejectsInvalidApplicationKind(t *testing.T) {
	err := Execute([]string{"databus", "app", "create", "--name", "db", "--app-name", "app", "--kind", "collector"}, io.Discard, io.Discard, nil)
	if err == nil {
		t.Fatal("expected invalid kind error")
	}
}

func TestParserRejectsDeprecatedApplicationCommands(t *testing.T) {
	for _, args := range [][]string{{"client"}, {"app-client"}} {
		err := Execute(args, io.Discard, io.Discard, nil)
		if err == nil || !strings.Contains(err.Error(), "unknown command") {
			t.Fatalf("expected deprecated command error for %q, got %v", args, err)
		}
	}
}

func TestParserRejectsExampleWithApplicationManifestOutput(t *testing.T) {
	err := Execute([]string{"databus", "app", "get", "--name", "db", "--app-name", "app", "--output", "app.json", "--example"}, io.Discard, io.Discard, nil)
	if err == nil || !strings.Contains(err.Error(), "--example cannot be used with --output") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestParserRejectsKindWithApplicationManifest(t *testing.T) {
	err := Execute([]string{"databus", "app", "create", "--name", "db", "--app-name", "app", "--config", "app.json", "--kind", "app"}, io.Discard, io.Discard, nil)
	if err == nil || !strings.Contains(err.Error(), "--kind cannot be used with --config") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestParserRecognizesNestedApplicationClientCommands(t *testing.T) {
	err := Execute([]string{"databus", "app", "client", "list"}, io.Discard, io.Discard, nil)
	if err == nil || !strings.Contains(err.Error(), "--name is required") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestParserShowsCloudApplicationArtifactAndTopicFlags(t *testing.T) {
	var out bytes.Buffer
	for _, test := range []struct {
		args []string
		want []string
	}{
		{[]string{"databus", "app", "get", "--help"}, []string{"--qos", "--types", "--generated", "--target-dir", "--manifest", "--zip"}},
		{[]string{"databus", "app", "client", "register", "--help"}, []string{"--zip"}},
		{[]string{"databus", "topic", "get", "--help"}, []string{"--topic", "--type-xml"}},
	} {
		out.Reset()
		if err := Execute(test.args, &out, io.Discard, nil); err != nil {
			t.Fatal(err)
		}
		for _, want := range test.want {
			if !strings.Contains(out.String(), want) {
				t.Fatalf("%v help missing %q: %s", test.args, want, out.String())
			}
		}
	}
}

func TestParserRejectsConflictingApplicationArtifactFlags(t *testing.T) {
	for _, flags := range [][]string{
		{"--zip", "--example"},
		{"--zip", "--manifest"},
		{"--zip", "--qos"},
		{"--zip", "--types"},
		{"--zip", "--generated"},
		{"--types", "--output", "application.json"},
		{"--zip", "--output", "application.json"},
	} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			args := append([]string{"databus", "app", "get", "--name", "db", "--app-name", "shapes"}, flags...)
			err := Execute(args, io.Discard, io.Discard, nil)
			if err == nil || clierror.From(err).Code != clierror.CodeInvalidArgument {
				t.Fatalf("expected invalid-argument error, got %v", err)
			}
		})
	}
}

func TestParserReportsMissingValuesWithoutPanic(t *testing.T) {
	err := Execute([]string{"databus", "query", "--name"}, io.Discard, io.Discard, nil)
	if err == nil {
		t.Fatal("expected missing value error")
	}
}

func TestParserRequiresExactlyOneObservabilityLinkAction(t *testing.T) {
	err := Execute([]string{"databus", "set-observability", "--name", "db"}, io.Discard, io.Discard, nil)
	if err == nil {
		t.Fatal("expected missing link action error")
	}
	err = Execute([]string{"databus", "set-observability", "--name", "db", "--service", "obs", "--unlink"}, io.Discard, io.Discard, nil)
	if err == nil {
		t.Fatal("expected mutually exclusive link action error")
	}
}

func TestParserRejectsInvalidLiveFormat(t *testing.T) {
	err := Execute([]string{"spy", "--format", "json"}, io.Discard, io.Discard, nil)
	if err == nil {
		t.Fatal("expected invalid format error")
	}
	err = Execute([]string{"gateway", "--format", "json"}, io.Discard, io.Discard, nil)
	if err == nil {
		t.Fatal("expected invalid format error for gateway")
	}
}

func TestParserRejectsSpyObsCommand(t *testing.T) {
	err := Execute([]string{"spy", "obs"}, io.Discard, io.Discard, nil)
	if err == nil {
		t.Fatal("expected unsupported spy command error")
	}
}

func TestParserEdgeProvisioningServiceHelp(t *testing.T) {
	var out bytes.Buffer
	err := Execute([]string{"edge-provisioning", "service"}, &out, &out, nil)
	if err != nil {
		t.Fatalf("expected nil for edge-provisioning service help, got %v", err)
	}
	if !strings.Contains(out.String(), "Manage Provisioning Services") || !strings.Contains(out.String(), "create") {
		t.Fatalf("unexpected edge-provisioning service help: %s", out.String())
	}
}

func TestParserEdgeProvisioningParticipantTemplateHelp(t *testing.T) {
	var out bytes.Buffer
	err := Execute([]string{"edge-provisioning", "participant-template"}, &out, &out, nil)
	if err != nil {
		t.Fatalf("expected nil for edge-provisioning participant-template help, got %v", err)
	}
	if !strings.Contains(out.String(), "Manage Participant Templates") || !strings.Contains(out.String(), "create") {
		t.Fatalf("unexpected edge-provisioning participant-template help: %s", out.String())
	}
}

func TestParserEdgeProvisioningCampaignHelp(t *testing.T) {
	var out bytes.Buffer
	err := Execute([]string{"edge-provisioning", "campaign"}, &out, &out, nil)
	if err != nil {
		t.Fatalf("expected nil for edge-provisioning campaign help, got %v", err)
	}
	if !strings.Contains(out.String(), "Manage Campaigns") || !strings.Contains(out.String(), "create") {
		t.Fatalf("unexpected edge-provisioning campaign help: %s", out.String())
	}
}

func TestParserDomainTemplateSecurityFlags(t *testing.T) {
	var out bytes.Buffer
	if err := Execute([]string{"edge-provisioning", "domain-template", "create", "--help"}, &out, &out, nil); err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--security-mode", "--psk-ttl-minutes", "--device-cert-ttl-minutes"} {
		if !strings.Contains(out.String(), flag) {
			t.Fatalf("missing domain template flag %s", flag)
		}
	}
	for _, test := range []struct {
		args []string
		want string
	}{
		{[]string{"--security-mode", "invalid"}, "--security-mode must be full or lightweight"},
		{[]string{"--security-mode", "lightweight", "--governance-template", "gov"}, "governance is not allowed"},
		{[]string{"--security-mode", "full"}, "--governance-template is required"},
	} {
		args := append([]string{"edge-provisioning", "domain-template", "create", "--service", "svc"}, test.args...)
		if err := Execute(args, io.Discard, io.Discard, nil); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("args=%v err=%v, want %q", test.args, err, test.want)
		}
	}
}

func TestParserEnrollmentDomainModeValidation(t *testing.T) {
	for _, route := range []struct {
		name            string
		args            []string
		participantFlag string
		postPath        string
	}{
		{"campaign", []string{"edge-provisioning", "campaign", "create", "--service", "svc", "--domain-tpl-id", "0:dom", "--enrollment-list", "devices.json"}, "--participant-tpl-id", "/edge-systems/svc/campaigns"},
		{"direct", []string{"edge-sync", "enroll-direct", "--service", "svc", "--domain-template-id", "0:dom", "--deployment-name", "SN", "--csr-file", "device.csr"}, "--participant-template-id", "/edge-systems/svc/enroll-node"},
		{"agent", []string{"edge-sync", "agent", "enroll", "--service", "svc", "--domain-tpl-id", "0:dom", "--deployment-name", "SN", "--mac", "AA:BB:CC:DD:EE:FF"}, "--participant-tpl-id", ""},
	} {
		for _, test := range []struct {
			name        string
			mode        string
			participant string
			want        string
		}{
			{"full", "full", "part", ""},
			{"lightweight", "lightweight", "", ""},
			{"legacy", "", "part", ""},
			{"missing-participant", "full", "", "is required for full-security domains"},
			{"forbidden-participant", "lightweight", "part", "is not allowed for lightweight-security domains"},
			{"invalid-mode", "invalid", "part", "invalid security mode"},
			{"lookup-failure", "unavailable", "part", "catalog unavailable"},
		} {
			t.Run(route.name+"/"+test.name, func(t *testing.T) {
				lookups, posts := 0, 0
				api := cloudapi.New(func() (string, error) { return "https://api.example.test", nil },
					func() (map[string]string, error) { return map[string]string{}, nil })
				api.HTTPClient = roundTripClient(func(request *http.Request) (*http.Response, error) {
					if request.Method == http.MethodGet {
						if request.URL.RequestURI() != "/edge-systems/svc/domain-templates" {
							t.Fatalf("unexpected catalog request: %s", request.URL.RequestURI())
						}
						lookups++
						if test.mode == "unavailable" {
							return stringResponse(http.StatusServiceUnavailable, "catalog unavailable"), nil
						}
						template := map[string]any{"templateId": "0:dom"}
						if test.mode != "" {
							template["securityMode"] = test.mode
						}
						body, err := json.Marshal(map[string]any{"domain_templates": []any{template}})
						if err != nil {
							t.Fatal(err)
						}
						return stringResponse(http.StatusOK, string(body)), nil
					}
					if request.Method != http.MethodPost || request.URL.RequestURI() != route.postPath {
						t.Fatalf("unexpected submission: %s %s", request.Method, request.URL.RequestURI())
					}
					posts++
					var payload map[string]any
					if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
						t.Fatal(err)
					}
					if route.name == "direct" && payload["serial"] != "SN" {
						t.Fatalf("deployment name = %v, want SN", payload["serial"])
					}
					participant, _ := payload["participantTemplateId"].(string)
					if participant != test.participant {
						t.Fatalf("participant = %q, want %q", participant, test.participant)
					}
					if test.participant == "" {
						if _, present := payload["participantTemplateId"]; present {
							t.Fatal("lightweight payload contains participantTemplateId")
						}
					}
					responseCode := http.StatusCreated
					if route.name == "direct" {
						responseCode = http.StatusOK
					}
					return stringResponse(responseCode, `{"domain_template_id":"0:dom"}`), nil
				})
				runner := commands.New(api, io.Discard)
				t.Chdir(t.TempDir())
				_, csr, err := mgcrypto.GeneratePrivateKeyAndCSR("svc", "part", "SN")
				if err != nil {
					t.Fatal(err)
				}
				for path, content := range map[string]string{"devices.json": `[{"serial":"SN","macs":[]}]`, "device.csr": csr} {
					if err := os.WriteFile(path, []byte(content), 0600); err != nil {
						t.Fatal(err)
					}
				}
				inbox := filepath.Join(t.TempDir(), "inbox")
				runtime := &app.Runtime{Commands: runner, EdgeSyncAgent: &edgesyncagent.Agent{InboxDir: inbox}}
				args := append([]string{}, route.args...)
				if test.participant != "" {
					args = append(args, route.participantFlag, test.participant)
				}
				err = Execute(args, io.Discard, io.Discard, runtime)
				if lookups != 1 {
					t.Fatalf("mode lookups = %d, want 1", lookups)
				}
				if test.want != "" {
					if err == nil || !strings.Contains(err.Error(), test.want) {
						t.Fatalf("error = %v, want %q", err, test.want)
					}
					if posts != 0 {
						t.Fatal("submitted invalid enrollment")
					}
					if _, statErr := os.Stat(inbox); !os.IsNotExist(statErr) {
						t.Fatalf("invalid enrollment created inbox: %v", statErr)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if route.name != "agent" {
					if posts != 1 {
						t.Fatalf("enrollment posts = %d, want 1", posts)
					}
					return
				}
				if posts != 0 {
					t.Fatal("inbox producer submitted enrollment directly")
				}
				data, err := os.ReadFile(filepath.Join(inbox, "enroll-svc-"+test.participant+".json"))
				if err != nil {
					t.Fatal(err)
				}
				var req edgesyncagent.EnrollRequest
				if err := json.Unmarshal(data, &req); err != nil {
					t.Fatal(err)
				}
				mode := test.mode
				if mode == "" {
					mode = "full"
				}
				if req.SecurityMode != mode || req.ParticipantID != test.participant || req.DomainTemplateID != "0:dom" || req.ServiceID != "svc" || req.Serial != "SN" {
					t.Fatalf("unexpected enrollment request: %+v", req)
				}
			})
		}
	}
}

func TestParserDeploymentNameHelp(t *testing.T) {
	for _, args := range [][]string{
		{"edge-sync"},
		{"edge-sync", "enroll"},
		{"edge-sync", "enroll-direct"},
		{"edge-sync", "agent"},
		{"edge-sync", "agent", "enroll"},
		{"edge-sync", "identity"},
		{"edge-sync", "permissions"},
		{"edge-sync", "psk"},
		{"edge-sync", "crl"},
		{"edge-sync", "renew-cert"},
		{"edge-sync", "status"},
		{"edge-provisioning", "participant", "revoke"},
	} {
		t.Run(strings.Join(args, "/"), func(t *testing.T) {
			var out bytes.Buffer
			if err := Execute(append(args, "--help"), &out, &out, nil); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), "--deployment-name") || strings.Contains(out.String(), "--serial") {
				t.Fatalf("inconsistent deployment flag help: %s", out.String())
			}
		})
	}
}

func TestParserRequiresDeploymentName(t *testing.T) {
	for _, args := range [][]string{
		{"edge-sync", "enroll"},
		{"edge-sync", "enroll-direct", "--service", "svc", "--domain-template-id", "dom"},
		{"edge-provisioning", "participant", "revoke", "--service", "svc", "--participant-id", "part", "--campaign-id", "campaign"},
	} {
		if err := Execute(args, io.Discard, io.Discard, nil); err == nil || err.Error() != "--deployment-name is required" {
			t.Fatalf("args=%v error=%v, want missing deployment name", args, err)
		}
	}
}

func TestParserEdgeProvisioningDeviceHelp(t *testing.T) {
	var out bytes.Buffer
	err := Execute([]string{"edge-provisioning", "participant"}, &out, &out, nil)
	if err != nil {
		t.Fatalf("expected nil for edge-provisioning participant help, got %v", err)
	}
	if !strings.Contains(out.String(), "Manage Participants") || !strings.Contains(out.String(), "list") {
		t.Fatalf("unexpected edge-provisioning participant help: %s", out.String())
	}
}

func TestParserEdgeSyncHelp(t *testing.T) {
	var out bytes.Buffer
	err := Execute([]string{"edge-sync"}, &out, &out, nil)
	if err != nil {
		t.Fatalf("expected nil for edge-sync help, got %v", err)
	}
	if !strings.Contains(out.String(), "Sync security artifacts") {
		t.Fatalf("unexpected edge-sync help: %s", out.String())
	}
}

func TestParserEdgeProvisioningServiceRequiresName(t *testing.T) {
	err := Execute([]string{"edge-provisioning", "service", "query"}, io.Discard, io.Discard, nil)
	if err == nil {
		t.Fatal("expected --name required error")
	}
}

func TestParserEdgeProvisioningProfileRequiresService(t *testing.T) {
	err := Execute([]string{"edge-provisioning", "profile", "list"}, io.Discard, io.Discard, nil)
	if err == nil {
		t.Fatal("expected --service required error")
	}
}

func TestParserEdgeSyncIdentityRequiresParticipantID(t *testing.T) {
	err := Execute([]string{"edge-sync", "identity"}, io.Discard, io.Discard, nil)
	if err == nil {
		t.Fatal("expected --participant-id required error")
	}
}

func TestParserEdgeSyncConnextDirRejectsNonDirectory(t *testing.T) {
	file := filepath.Join(t.TempDir(), "rafa")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatalf("setup: %v", err)
	}
	err := Execute([]string{"edge-sync", "identity", "--connext-dir", file}, io.Discard, io.Discard, nil)
	if err == nil || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("expected not-a-directory error, got %v", err)
	}
}

func TestParserEdgeSyncConnextDirCreatesMissingDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "rafa")
	err := Execute([]string{"edge-sync", "identity", "--connext-dir", dir}, io.Discard, io.Discard, nil)
	if err == nil || !strings.Contains(err.Error(), "--participant-id") {
		t.Fatalf("expected --participant-id required error once connext-dir is valid, got %v", err)
	}
	info, statErr := os.Stat(dir)
	if statErr != nil || !info.IsDir() {
		t.Fatalf("expected --connext-dir to be created, stat err=%v", statErr)
	}
}

func TestRootHelpShowsOperatorCommands(t *testing.T) {
	var out bytes.Buffer
	_ = Execute(nil, &out, &out, nil)
	output := out.String()
	if !strings.Contains(output, "edge-provisioning") ||
		!strings.Contains(output, "edge-sync") {
		t.Fatalf("expected operator commands in root help: %s", output)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

func roundTripClient(fn roundTripFunc) *http.Client {
	return &http.Client{Transport: fn}
}

func stringResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

type parserAuthConfigProvider struct {
	apiHost string
}

func (provider parserAuthConfigProvider) GetConfig() (map[string]string, error) {
	return map[string]string{"api_host": provider.apiHost}, nil
}

func (parserAuthConfigProvider) GetClientID() string                 { return "client-id" }
func (parserAuthConfigProvider) RequireConfiguration(io.Writer) bool { return true }

func TestRegisterClientTargetDirectory(t *testing.T) {
	for _, zipOutput := range []bool{false, true} {
		t.Run(map[bool]string{false: "directory", true: "zip"}[zipOutput], func(t *testing.T) {
			t.Chdir(t.TempDir())
			target := filepath.Join("nested", "custom bundle")
			api := cloudapi.New(func() (string, error) { return "https://manager.test", nil }, func() (map[string]string, error) { return nil, nil })
			var requestedCSR string
			api.HTTPClient = roundTripClient(func(request *http.Request) (*http.Response, error) {
				switch request.Method + " " + request.URL.Path {
				case "GET /databuses/db/applications/app":
					return stringResponse(http.StatusOK, `{"bundle":{"version":2,"qos":"<qos/>","types":"<types/>","application":"<app/>","example":"# example","readme":"# readme"},"manifest":{"topics":[]}}`), nil
				case "POST /databuses/db/applications/app/clients":
					var payload map[string]string
					if err := json.NewDecoder(request.Body).Decode(&payload); err != nil {
						t.Fatal(err)
					}
					if payload["client_id"] != "client" {
						t.Fatalf("client ID = %q", payload["client_id"])
					}
					requestedCSR = payload["csr"]
					return stringResponse(http.StatusCreated, `{"client_id":"client","secure_files":{}}`), nil
				default:
					t.Errorf("unexpected request: %s %s", request.Method, request.URL.Path)
					return stringResponse(http.StatusNotFound, `{}`), nil
				}
			})
			runtime := app.NewRuntime(t.TempDir(), io.Discard)
			runtime.Commands.API = api
			args := []string{"databus", "app", "client", "register", "--name", "db", "--app-name", "app", "--client-id", "client", "--gen-private-key", "--target-dir", target}
			if zipOutput {
				args = append(args, "--zip")
			}
			if err := Execute(args, io.Discard, io.Discard, runtime); err != nil {
				t.Fatal(err)
			}
			if zipOutput {
				archive, err := zip.OpenReader(filepath.Join(target, "db-app-client.zip"))
				if err != nil {
					t.Fatal(err)
				}
				defer archive.Close()
				key, err := archive.Open("db-app-client/generated/security/client.key")
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(key)
				key.Close()
				if err != nil {
					t.Fatal(err)
				}
				assertRegisteredKey(t, data, requestedCSR)
			} else {
				data, err := os.ReadFile(filepath.Join(target, "generated", "security", "client.key"))
				if err != nil {
					t.Fatal(err)
				}
				assertRegisteredKey(t, data, requestedCSR)
			}
		})
	}
}

func TestEdgeSyncOutputSelectionKeepsStoreBoundary(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"identityCertPem":"test certificate"}`)
	}))
	defer server.Close()
	for _, scenario := range []string{"file", "new-directory", "store-child"} {
		t.Run(scenario, func(t *testing.T) {
			work, storage := t.TempDir(), t.TempDir()
			selected := filepath.Join(work, "selected")
			if err := os.Symlink(storage, selected); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			rt := app.NewRuntime(work, io.Discard)
			rt.EdgeProvision.NewMTLSClient = func(url, _, _, _, _ string) (*edgeprovision.Client, error) {
				return edgeprovision.NewClient(url), nil
			}
			args := []string{"identity", "--url", server.URL, "--cert", "cert", "--key", "key", "--ca", "ca", "--service", "service", "--domain-tpl-id", "domain", "--participant-tpl-id", "participant", "--deployment-name", "node"}
			output := filepath.Join(storage, "cert.pem")
			switch scenario {
			case "file":
				args = append(args, "--output", filepath.Join(selected, "cert.pem"))
			case "new-directory":
				args = append(args, "--output", filepath.Join(selected, "new")+string(filepath.Separator))
				output = filepath.Join(storage, "new", "identity.crt")
			case "store-child":
				if err := os.Symlink(storage, filepath.Join(work, ".connext")); err != nil {
					t.Fatal(err)
				}
			}
			cmd := newEdgeSyncCommand(rt)
			cmd.SetArgs(args)
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			err := cmd.Execute()
			if scenario == "store-child" {
				if err == nil {
					t.Fatal("accepted symlink under project base")
				}
				entries, err := os.ReadDir(storage)
				if err != nil || len(entries) != 0 {
					t.Fatalf("output escaped: %v, %v", entries, err)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(output)
				if err != nil || string(data) != "test certificate" {
					t.Fatalf("certificate=%q, %v", data, err)
				}
			}
		})
	}
}

func TestAgentDefaultLogUsesSelectedProjectBase(t *testing.T) {
	for _, disabled := range []bool{false, true} {
		t.Run(fmt.Sprint(disabled), func(t *testing.T) {
			base := t.TempDir()
			selected := filepath.Join(t.TempDir(), "project")
			if err := os.Symlink(base, selected); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			t.Chdir(selected)
			t.Setenv("PWD", selected)
			rt := app.NewRuntime(selected, io.Discard)
			rt.EdgeSyncAgent.NonInteractive = true
			cmd := newEdgeSyncCommand(rt)
			args := []string{"agent"}
			if disabled {
				args = append(args, "--log-file", "")
			}
			cmd.SetArgs(args)
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), "Unattended enrollment requires") {
				t.Fatalf("startup did not reach enrollment prompt: %v", err)
			}
			info, err := os.Stat(filepath.Join(base, ".connext", "agent", "rticloud-edge-agent.log"))
			if disabled {
				if !os.IsNotExist(err) {
					t.Fatalf("disabled log created: %v", err)
				}
			} else if err != nil || !info.Mode().IsRegular() {
				t.Fatalf("default log missing: %v", err)
			} else if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
				t.Errorf("default log permissions = %o, want 600", info.Mode().Perm())
			}
		})
	}
}

func assertRegisteredKey(t *testing.T, keyPEM []byte, csrPEM string) {
	t.Helper()
	keyBlock, _ := pem.Decode(keyPEM)
	csrBlock, _ := pem.Decode([]byte(csrPEM))
	if keyBlock == nil || csrBlock == nil {
		t.Fatal("missing PEM key or CSR")
	}
	key, err := x509.ParseECPrivateKey(keyBlock.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.ParseCertificateRequest(csrBlock.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := csr.CheckSignature(); err != nil {
		t.Fatal(err)
	}
	if !key.PublicKey.Equal(csr.PublicKey) || csr.Subject.CommonName != "db.app.client" {
		t.Fatalf("persisted key does not match client registration CSR: subject=%v", csr.Subject)
	}
}
