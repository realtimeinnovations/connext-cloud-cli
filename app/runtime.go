// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package app

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/realtimeinnovations/connext-cloud-cli/auth"
	"github.com/realtimeinnovations/connext-cloud-cli/cloudapi"
	"github.com/realtimeinnovations/connext-cloud-cli/commands"
	"github.com/realtimeinnovations/connext-cloud-cli/common"
	"github.com/realtimeinnovations/connext-cloud-cli/config"
	mgcrypto "github.com/realtimeinnovations/connext-cloud-cli/crypto"
	"github.com/realtimeinnovations/connext-cloud-cli/edgeprovision"
	"github.com/realtimeinnovations/connext-cloud-cli/edgesyncagent"
	"github.com/realtimeinnovations/connext-cloud-cli/gateway"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/clierror"
	internalconnext "github.com/realtimeinnovations/connext-cloud-cli/internal/connext"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/edgestore"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/fileoutput"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/httputil"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/prompt"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/terminal"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/tui"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/update"
	"github.com/realtimeinnovations/connext-cloud-cli/spy"
)

const (
	downloadConnextLicenseLabel       = "Download a license from evaluation.rti.com"
	enterConnextLicensePathLabel      = "Enter license path"
	manualDownloadConnextLicenseLabel = "Manually download a license"
	cancelConnextLicenseLabel         = "Cancel"
	evaluationLicenseURL              = "https://evaluation.rti.com/workspaces/license"
)

type Runtime struct {
	NonInteractive bool
	Out            io.Writer
	Config         *config.Manager
	Auth           *auth.Manager
	WorkAuth       *auth.Manager
	CloudAPI       *cloudapi.Client
	Commands       *commands.Runner
	License        *commands.Runner
	Gateway        *gateway.GatewayApp
	Spy            *spy.App
	EdgeProvision  *edgeprovision.Runner
	EdgeStore      *edgestore.Store
	EdgeSyncAgent  *edgesyncagent.Agent
	Updater        *update.Manager
}

func NewRuntime(workDir string, out io.Writer) *Runtime {
	if workDir == "" {
		workDir = "."
	}
	// Resolve the project base before appending managed .connext paths.
	// Invalid inputs remain intact for output preflight to reject.
	if resolved, err := fileoutput.ResolveDirectory(workDir); err == nil {
		workDir = resolved
	}

	configManager := config.New("")
	authManager := auth.New(configManager, "")
	authManager.Stdout = out
	cloudClient := cloudapi.New(configManager.GetAPIURL, authManager.GetAuthHeaders)
	cloudClient.Out = out
	commandRunner := commands.New(cloudClient, out)
	commandRunner.CSRGenerator = mgcrypto.GeneratePrivateKeyAndCSR
	evaluationAuthManager := auth.NewEvaluationManager("")
	evaluationAuthManager.Stdout = out
	evaluationClient := cloudapi.New(auth.EvaluationAPIURL, evaluationAuthManager.GetAuthHeaders)
	evaluationClient.Out = out
	licenseRunner := commands.New(evaluationClient, out)
	runtimeRef := &Runtime{}
	gatewayApp := gateway.NewGatewayApp(workDir, out)
	gatewayApp.APIGet = func(path string) (map[string]any, error) {
		response, err := cloudClient.Get(path)
		return decodeCommandJSON(response, err, "GET", path, configManager.GetAPIURLSafe(), "gateway")
	}
	gatewayApp.APIPost = func(path string, payload map[string]any) (map[string]any, error) {
		response, err := cloudClient.Post(path, payload)
		return decodeCommandJSON(response, err, "POST", path, configManager.GetAPIURLSafe(), "gateway")
	}
	gatewayApp.CurrentZoneFunc = func() string { return currentZone(configManager) }
	gatewayApp.DiscoverConnextInstallFn = func() (gateway.ConnextInstall, error) {
		var confirm internalconnext.Confirmer
		if !runtimeRef.NonInteractive {
			confirm = internalconnext.ConfirmationFromSelector(gatewayApp.SelectFunc)
		}
		return internalconnext.DiscoverInstall(nil, internalconnext.DiscoveryOptions{Confirmations: confirm, Output: out, MinVersion: gateway.MinConnextVersion, ExecutableName: "rtiroutingservice", CommandName: "gateway"})
	}
	gatewayApp.GenerateCSRFunc = mgcrypto.GeneratePrivateKeyAndCSR
	spyApp := spy.NewApp(workDir, out)
	spyApp.APIGet = func(path string) (map[string]any, error) {
		response, err := cloudClient.Get(path)
		return decodeCommandJSON(response, err, "GET", path, configManager.GetAPIURLSafe(), "spy")
	}
	spyApp.APIPost = func(path string, payload map[string]any) (map[string]any, error) {
		response, err := cloudClient.Post(path, payload)
		return decodeCommandJSON(response, err, "POST", path, configManager.GetAPIURLSafe(), "spy")
	}
	spyApp.CurrentZoneFunc = func() string { return currentZone(configManager) }
	spyApp.DiscoverConnextInstallFn = func() (spy.ConnextInstall, error) {
		var confirm internalconnext.Confirmer
		if !runtimeRef.NonInteractive {
			confirm = internalconnext.ConfirmationFromSelector(spyApp.SelectFunc)
		}
		return internalconnext.DiscoverInstall(nil, internalconnext.DiscoveryOptions{Confirmations: confirm, Output: out, MinVersion: spy.MinConnextVersion, ExecutableName: "rtiddsspy", CommandName: "spy"})
	}
	spyApp.GenerateCSRFunc = mgcrypto.GeneratePrivateKeyAndCSR
	edgeProvisionRunner := edgeprovision.NewRunner(out)
	edgeStoreRunner := edgestore.New(filepath.Join(workDir, ".connext"))
	commandRunner.EdgeStore = edgeStoreRunner
	agentApp := edgesyncagent.NewAgent(edgeStoreRunner, out)
	agentApp.In = os.Stdin
	agentApp.EnrollFunc = func(serviceID, participantID, serial string, macs []string, csrFile, keyFile, campaignToken string) (string, error) {
		return commandRunner.EnrollDevice(serviceID, participantID, serial, macs, csrFile, keyFile, campaignToken)
	}
	agentApp.EnrollDirectFunc = func(serviceID, domainTemplateID, participantTemplateID, serial string, macs []string, deviceName, csrFile, keyFile string) (string, string, error) {
		return commandRunner.EnrollDeviceDirect(serviceID, domainTemplateID, participantTemplateID, serial, macs, deviceName, csrFile, keyFile, false)
	}
	agentApp.ListServicesFunc = commandRunner.FetchEdgeSystems
	agentApp.ListDomainTemplatesFunc = commandRunner.FetchDomainTemplates
	agentApp.ListParticipantTemplatesFunc = commandRunner.FetchParticipantTemplates
	agentApp.GetDomainTemplateModeFunc = commandRunner.FetchDomainTemplateMode
	// newAgentEdgeRunner builds an edgeprovision.Runner configured for the agent
	// (log-file output + current debug flag).  Each artifact closure below builds
	// one on demand because cert/key/ca/URL come from the per-call store slot.
	newAgentEdgeRunner := func() *edgeprovision.Runner {
		r := edgeprovision.NewRunner(agentApp.LogOut)
		r.Debug = agentApp.Debug
		return r
	}
	agentApp.RequestIdentityFunc = func(url, cert, key, ca, serverAddr, csrFile, output string) error {
		return newAgentEdgeRunner().RequestIdentity(url, cert, key, ca, serverAddr, csrFile, output)
	}
	agentApp.RequestPermissionsFunc = func(url, cert, key, ca, serverAddr, output string) error {
		return newAgentEdgeRunner().RequestPermissions(url, cert, key, ca, serverAddr, output)
	}
	agentApp.RequestPSKFunc = func(url, cert, key, ca, serverAddr, output string) error {
		return newAgentEdgeRunner().RequestPSK(url, cert, key, ca, serverAddr, output)
	}
	agentApp.GetCRLFunc = func(url, cert, key, ca, serverAddr, output string) error {
		return newAgentEdgeRunner().GetCRL(url, cert, key, ca, serverAddr, output)
	}
	agentApp.RenewDeviceCertFunc = func(url, cert, key, ca, serverAddr, csrFile string, validityMinutes int, output string) error {
		return newAgentEdgeRunner().RenewDeviceCert(url, cert, key, ca, serverAddr, csrFile, validityMinutes, output)
	}
	agentApp.GenerateKeyAndCSRFunc = generateAgentKeyAndCSR
	agentApp.GenerateCSRFromKeyFunc = generateAgentCSRFromKey
	updater := update.New(configManager, out)
	*runtimeRef = Runtime{
		Out:           out,
		Config:        configManager,
		Auth:          authManager,
		WorkAuth:      evaluationAuthManager,
		CloudAPI:      cloudClient,
		Commands:      commandRunner,
		License:       licenseRunner,
		Gateway:       gatewayApp,
		Spy:           spyApp,
		EdgeProvision: edgeProvisionRunner,
		EdgeStore:     edgeStoreRunner,
		EdgeSyncAgent: agentApp,
		Updater:       updater,
	}
	return runtimeRef
}

var (
	runtimeCheckMinVersion = func() string {
		if internalconnext.CompareVersion(spy.MinConnextVersion, gateway.MinConnextVersion) > 0 {
			return spy.MinConnextVersion
		}
		return gateway.MinConnextVersion
	}
	gatewayLaunchMinVersion = func() string { return gateway.MinConnextVersion }
	spyLaunchMinVersion     = func() string { return spy.MinConnextVersion }
)

func (runtime *Runtime) RunUpdate(ctx context.Context, out, errOut io.Writer, options update.Options) error {
	if runtime == nil || runtime.Updater == nil {
		return fmt.Errorf("update manager is not configured")
	}
	runtime.Updater.Out = out
	runtime.Updater.ErrOut = errOut
	err := runtime.Updater.Run(ctx, options)
	if options.CheckOnly {
		printRuntimeUpdateCheck(out, runtimeCheckMinVersion())
	}
	return err
}

func printRuntimeUpdateCheck(out io.Writer, minVersion string) {
	if out == nil {
		return
	}
	status, err := internalconnext.InspectSharedRuntime(minVersion)
	if err != nil {
		return
	}
	if path, hint := status.TargetOwnershipIssue(); path != "" {
		_, _ = fmt.Fprintf(out, "%s\n%s\n%s\n", status.TargetProblem, path, hint)
		return
	}
	switch {
	case status.UpdateKind == internalconnext.RuntimeUpdateRequired:
		_, _ = fmt.Fprintf(out, "Connext runtime %s or later is required.\n", status.MinVersion)
		_, _ = fmt.Fprintln(out, "Run rticloud runtime update to install a compatible runtime.")
	case status.Selected != nil && status.UpdateKind == internalconnext.RuntimeUpdateNone:
		_, _ = fmt.Fprintf(out, "Connext runtime %s is up to date.\n", status.Selected.Version)
	case status.Selected == nil && status.Damaged:
		_, _ = fmt.Fprintln(out, status.DamagedProblem)
		_, _ = fmt.Fprintf(out, "Run rticloud runtime update to install %s.\n", status.TargetVersion)
	default:
		_, _ = fmt.Fprintf(out, "Connext runtime %s is available.\n", status.TargetVersion)
		_, _ = fmt.Fprintln(out, "Run rticloud runtime update to install it.")
	}
}

func (runtime *Runtime) RunRuntimeUpdate(ctx context.Context, out io.Writer) error {
	var confirm internalconnext.Confirmer
	if runtime != nil && !runtime.NonInteractive {
		var selectFn prompt.SelectFunc
		if runtime.Gateway != nil && runtime.Gateway.SelectFunc != nil {
			selectFn = runtime.Gateway.SelectFunc
		} else {
			selectFn = func(message string, choices []string, defaultChoice string) (string, error) {
				return prompt.Selector{In: os.Stdin, Out: out}.Select(message, choices, defaultChoice)
			}
		}
		confirm = internalconnext.ConfirmationFromSelector(selectFn)
	}
	return internalconnext.UpdateSharedRuntime(internalconnext.UpdateRuntimeOptions{
		Context:       ctx,
		Output:        out,
		Confirmations: confirm,
	})
}

func (runtime *Runtime) RunRuntimeUninstall(version string, out io.Writer) error {
	return internalconnext.UninstallSharedRuntime(version, out)
}

func (runtime *Runtime) ConfigureConnextDir(path string) error {
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		return &clierror.Error{Code: clierror.CodeInvalidArgument, Message: fmt.Sprintf("--connext-dir %q exists but is not a directory", path)}
	}
	resolved, err := fileoutput.ResolveDirectory(path)
	if err != nil {
		return fmt.Errorf("--connext-dir %q: %w", path, err)
	}
	if err := fileoutput.MkdirAll(resolved, 0o755); err != nil {
		return fmt.Errorf("--connext-dir %q could not be created: %w", path, err)
	}
	path = resolved

	if runtime != nil && runtime.EdgeStore != nil {
		runtime.EdgeStore.ConnextDir = path
	}
	return nil
}

func (runtime *Runtime) Logout() error {
	var errs []error
	if runtime.Auth != nil {
		errs = append(errs, runtime.Auth.Logout())
	}
	if runtime.WorkAuth != nil {
		errs = append(errs, runtime.WorkAuth.Logout())
	}
	return errors.Join(errs...)
}

// generateAgentKeyAndCSR generates a fresh ECDSA P-256 private key and a CSR
// for the given common name and organisation, writing both PEM files to tmpDir.
func generateAgentKeyAndCSR(commonName, org, tmpDir string) (keyPath, csrPath string, err error) {
	tmpDir, err = fileoutput.ResolveDirectory(tmpDir)
	if err != nil {
		return "", "", err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return "", "", err
	}
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	keyPath = filepath.Join(tmpDir, "identity.key")
	if err := fileoutput.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return "", "", err
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: commonName, Organization: []string{org}},
	}, key)
	if err != nil {
		return "", "", err
	}
	csrPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER})
	csrPath = filepath.Join(tmpDir, "identity.csr")
	if err := fileoutput.WriteFile(csrPath, csrPEM, 0o644); err != nil {
		return "", "", err
	}
	return keyPath, csrPath, nil
}

// generateAgentCSRFromKey creates a CSR from an existing PEM-encoded private
// key, writing the CSR PEM file to tmpDir.  Used for identity renewal so the
// device key is never rotated.
func generateAgentCSRFromKey(commonName, org string, keyPEM []byte, tmpDir string) (csrPath string, err error) {
	tmpDir, err = fileoutput.ResolveDirectory(tmpDir)
	if err != nil {
		return "", err
	}
	block, _ := pem.Decode(keyPEM)
	if block == nil {
		return "", fmt.Errorf("no PEM block found in key data")
	}
	var signer crypto.Signer
	switch block.Type {
	case "EC PRIVATE KEY":
		signer, err = x509.ParseECPrivateKey(block.Bytes)
	case "RSA PRIVATE KEY":
		signer, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "PRIVATE KEY":
		var parsed any
		parsed, err = x509.ParsePKCS8PrivateKey(block.Bytes)
		if err == nil {
			var ok bool
			signer, ok = parsed.(crypto.Signer)
			if !ok {
				return "", fmt.Errorf("PKCS8 key is not a signer")
			}
		}
	default:
		return "", fmt.Errorf("unsupported PEM block type: %s", block.Type)
	}
	if err != nil {
		return "", fmt.Errorf("parsing private key: %w", err)
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject: pkix.Name{CommonName: commonName, Organization: []string{org}},
	}, signer)
	if err != nil {
		return "", err
	}
	csrPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csrDER})
	csrPath = filepath.Join(tmpDir, "identity.csr")
	if err := fileoutput.WriteFile(csrPath, csrPEM, 0o644); err != nil {
		return "", err
	}
	return csrPath, nil
}

func decodeCommandJSON(response *http.Response, err error, method string, path string, apiHost string, command string) (map[string]any, error) {
	if err != nil {
		var typed *clierror.Error
		if errors.Is(err, config.ErrNotConfigured) || errors.As(err, &typed) {
			return nil, suppressResetHint(gateway.GatewayError{Message: err.Error(), Cause: err})
		}
		message := gateway.FormatAPIConnectionError(method, apiHost, path, err)
		if command != "gateway" {
			message = strings.ReplaceAll(message, "rticloud gateway", "rticloud "+command)
		}
		return nil, suppressResetHint(gateway.GatewayError{Message: message, Cause: err})
	}
	defer response.Body.Close()
	body, readErr := io.ReadAll(response.Body)
	if readErr != nil {
		return nil, suppressResetHint(readErr)
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusCreated {
		apiErr := gateway.GatewayError{Message: "Error: " + httputil.FormatError(response.StatusCode, body), Cause: httputil.NewStatusError(response.StatusCode, body)}
		if response.StatusCode == http.StatusNotFound {
			return nil, apiErr
		}
		return nil, suppressResetHint(apiErr)
	}
	if len(body) == 0 {
		return map[string]any{}, nil
	}
	payload := map[string]any{}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, suppressResetHint(err)
	}
	return payload, nil
}

type resetHintSuppressedError struct {
	err error
}

func (err resetHintSuppressedError) Error() string {
	return err.err.Error()
}

func (err resetHintSuppressedError) Unwrap() error {
	return err.err
}

func suppressResetHint(err error) error {
	return resetHintSuppressedError{err: err}
}

func resetHintError(err error) (error, bool) {
	var suppressed resetHintSuppressedError
	if errors.As(err, &suppressed) {
		return suppressed.err, false
	}
	return err, true
}

func currentZone(manager *config.Manager) string {
	configValues, err := manager.GetConfig()
	if err != nil {
		return "unknown"
	}
	apiHost := configValues["api_host"]
	for zone, url := range config.RegionURLMap {
		if apiHost == url {
			return zone
		}
	}
	if apiHost == "" {
		return "unknown"
	}
	trimmed := strings.TrimPrefix(strings.TrimPrefix(apiHost, "https://"), "http://")
	trimmed = strings.SplitN(trimmed, ".", 2)[0]
	trimmed = strings.SplitN(trimmed, ":", 2)[0]
	return trimmed
}

func (runtime *Runtime) RunSpy(format string, skipPreflight bool) error {
	configValues, err := runtime.Spy.ReadConfig()
	if err != nil {
		return err
	}
	existingConfig := configValues != nil
	if configValues == nil {
		if runtime.NonInteractive {
			return clierror.InputRequired("No Spy project configuration is available. Run 'rticloud spy' interactively to configure this project first.", "configure_spy_project")
		}
		if skipPreflight {
			return common.UserError{Message: "No spy configuration found in this project.\n\nRun without --skip-preflight to configure this project:\n  rticloud spy"}
		}
	}
	if configValues == nil {
		configValues, err = runtime.Spy.ConfigureFirstRun()
		if err != nil {
			return err
		}
	}
	runtime.Spy.PrintConfigSummary(configValues)
	databusSecure := false
	if skipPreflight {
		if err := runtime.Spy.ValidateLocalArtifacts(configValues); err != nil {
			return err
		}
		databusSecure = runtime.Spy.LocalSecureArtifacts()
	} else {
		if existingConfig {
			_, _ = fmt.Fprint(runtime.Out, spy.RenderInfoMessage("Checking service status. To skip this check, rerun with --skip-preflight."))
		}
		if err := runtime.Spy.ValidateConfigResources(configValues); err != nil {
			return spyPreflightError(configValues, existingConfig, err)
		}
		if err := runtime.Spy.DownloadArtifacts(configValues, false); err != nil {
			return err
		}
		databusSecure, err = runtime.Spy.EnsureSecureArtifacts(configValues)
		if err != nil {
			return err
		}
	}
	var confirm internalconnext.Confirmer
	if !runtime.NonInteractive {
		confirm = internalconnext.ConfirmationFromSelector(runtime.Spy.SelectFunc)
	}
	connext, useLock, err := resolveAndLockRuntimeConnext(configValues, existingConfig, skipPreflight, confirm, internalconnext.DiscoveryOptions{
		Output:         runtime.Out,
		MinVersion:     spyLaunchMinVersion(),
		ExecutableName: "rtiddsspy",
		RequiredTools:  []string{"rtiddsspy"},
		CommandName:    "spy",
	})
	if err != nil {
		return wrapConnextRuntimeError(err)
	}
	defer useLock.Release()
	if err := runtime.ensureConnextLicense(connext, runtime.Spy.SelectFunc, runtime.Spy.InputFunc, skipPreflight); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(runtime.Out, "Using Connext runtime %s at %s.\n", connext.Version, connext.Path)
	_, err = runtime.Spy.RunWithOptions(configValues, connext, databusSecure, spy.RunOptions{TextOutput: runtime.liveTextOutput(format)})
	return err
}

func spyPreflightError(config map[string]any, existingConfig bool, err error) error {
	err, showResetHint := resetHintError(err)
	if existingConfig && spy.HasDatabus(config) && showResetHint {
		return common.UserError{Message: err.Error() + "\n\n" + spy.DatabusResetHint(), Cause: err}
	}
	return err
}

func (runtime *Runtime) RunGateway(format string, skipPreflight bool) error {
	configValues, err := runtime.Gateway.ReadConfig()
	if err != nil {
		return err
	}
	existingConfig := configValues != nil
	if configValues == nil {
		if runtime.NonInteractive {
			return clierror.InputRequired("No Gateway project configuration is available. Run 'rticloud gateway' interactively to configure this project first.", "configure_gateway_project")
		}
		if skipPreflight {
			return gateway.GatewayError{Message: "No gateway configuration found in this project.\n\nRun without --skip-preflight to configure this project:\n  rticloud gateway"}
		}
	}
	if configValues == nil {
		configValues, err = runtime.Gateway.ConfigureFirstRun()
		if err != nil {
			return err
		}
	}
	runtime.Gateway.PrintConfigSummary(configValues)
	databusSecure := false
	collectorSecure := false
	if skipPreflight {
		if err := runtime.Gateway.ValidateLocalArtifacts(configValues); err != nil {
			return err
		}
		databusSecure, collectorSecure = runtime.Gateway.LocalSecureArtifacts()
	} else {
		if existingConfig {
			_, _ = fmt.Fprint(runtime.Out, gateway.RenderInfoMessage("Checking service status. To skip this check, rerun with --skip-preflight."))
		}
		if err := runtime.Gateway.ValidateConfigResources(configValues); err != nil {
			return gatewayPreflightError(configValues, existingConfig, err)
		}
		if err := runtime.Gateway.DownloadArtifacts(configValues, false); err != nil {
			return err
		}
		databusSecure, collectorSecure, err = runtime.Gateway.EnsureSecureArtifacts(configValues)
		if err != nil {
			return err
		}
	}
	var confirm internalconnext.Confirmer
	if !runtime.NonInteractive {
		confirm = internalconnext.ConfirmationFromSelector(runtime.Gateway.SelectFunc)
	}
	var connext gateway.ConnextInstall
	if gateway.HasDatabus(configValues) {
		requiredTools := []string{"rtiroutingservice"}
		if gateway.HasObservability(configValues) {
			requiredTools = append(requiredTools, "rticollectorservicelite")
		}
		var useLock *internalconnext.RuntimeUseLock
		connext, useLock, err = resolveAndLockRuntimeConnext(configValues, existingConfig, skipPreflight, confirm, internalconnext.DiscoveryOptions{
			Output:         runtime.Out,
			MinVersion:     gatewayLaunchMinVersion(),
			ExecutableName: "rtiroutingservice",
			RequiredTools:  requiredTools,
			CommandName:    "gateway",
		})
		if err != nil {
			return wrapConnextRuntimeError(err)
		}
		defer useLock.Release()
		if err := runtime.ensureConnextLicense(connext, runtime.Gateway.SelectFunc, runtime.Gateway.InputFunc, skipPreflight); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(runtime.Out, "Using Connext runtime %s at %s.\n", connext.Version, connext.Path)
		// Start the collector as a background process alongside the routing service.
		collectorPID := 0
		if gateway.HasObservability(configValues) {
			collectorCmd, startErr := runtime.Gateway.StartCollector(configValues, connext, collectorSecure)
			if startErr != nil {
				return startErr
			}
			collectorPID = collectorCmd.Process.Pid
			// Wait for the background collector to exit BEFORE releasing the shared use lock.
			defer runtime.Gateway.StopCollector()
		}
		_, err = runtime.Gateway.RunRoutingServiceWithOptions(configValues, connext, collectorPID, databusSecure, collectorSecure, gateway.RunOptions{TextOutput: runtime.liveTextOutput(format)})
		return err
	}
	if gateway.HasObservability(configValues) {
		var useLock *internalconnext.RuntimeUseLock
		connext, useLock, err = resolveAndLockRuntimeConnext(configValues, existingConfig, skipPreflight, confirm, internalconnext.DiscoveryOptions{
			Output:         runtime.Out,
			MinVersion:     gatewayLaunchMinVersion(),
			ExecutableName: "rticollectorservicelite",
			RequiredTools:  []string{"rticollectorservicelite"},
			CommandName:    "gateway",
		})
		if err != nil {
			return wrapConnextRuntimeError(err)
		}
		defer useLock.Release()
		if err := runtime.ensureConnextLicense(connext, runtime.Gateway.SelectFunc, runtime.Gateway.InputFunc, skipPreflight); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(runtime.Out, "Using Connext runtime %s at %s.\n", connext.Version, connext.Path)
		_, err = runtime.Gateway.RunCollectorServiceWithOptions(configValues, connext, collectorSecure, gateway.RunOptions{TextOutput: runtime.liveTextOutput(format)})
		return err
	}
	return nil
}

func wrapConnextRuntimeError(err error) error {
	if internalconnext.IsRequiredUpdateError(err) {
		return &clierror.Error{
			Code:           clierror.CodeConnextUpdateRequired,
			Message:        err.Error(),
			RequiredAction: "update_connext_runtime",
			Cause:          err,
		}
	}
	return err
}

func gatewayPreflightError(config map[string]any, existingConfig bool, err error) error {
	err, showResetHint := resetHintError(err)
	if existingConfig && (gateway.HasDatabus(config) || gateway.HasObservability(config)) && showResetHint {
		return gateway.GatewayError{Message: err.Error() + "\n\n" + gateway.DatabusResetHint(), Cause: err}
	}
	return err
}

// First-run setup has already resolved and confirmed the installation for this
// invocation. Returning projects must resolve again rather than trust a stale
// saved path, so managed version upgrades and NDDSHOME changes take effect.
func resolveAndLockRuntimeConnext(values map[string]any, existingConfig, skipPreflight bool, confirm internalconnext.Confirmer, options internalconnext.DiscoveryOptions) (internalconnext.Install, *internalconnext.RuntimeUseLock, error) {
	connext, err := resolveRuntimeConnext(values, existingConfig, skipPreflight, confirm, options)
	if err != nil {
		return internalconnext.Install{}, nil, err
	}
	useLock, err := internalconnext.LockRuntimeForLaunch(connext, options)
	if err != nil {
		return internalconnext.Install{}, nil, err
	}
	return connext, useLock, nil
}

func resolveRuntimeConnext(values map[string]any, existingConfig, skipPreflight bool, confirm internalconnext.Confirmer, options internalconnext.DiscoveryOptions) (internalconnext.Install, error) {
	if !existingConfig {
		if home := common.NestedString(values, "runtime", "connext_home"); home != "" {
			resolved, err := fileoutput.ResolveDirectory(home)
			if err != nil {
				return internalconnext.Install{}, err
			}
			return internalconnext.ValidateInstall(resolved, options)
		}
	}
	options.AcceptExternalNDDSHome = skipPreflight
	options.Confirmations = confirm
	return internalconnext.DiscoverInstall(nil, options)
}

func (runtime *Runtime) liveTextOutput(format string) bool {
	return format == "text" || terminal.PlainOutputRequested(runtime.Out)
}

var errChooseAnotherConnextLicense = errors.New("choose another Connext license")

func (runtime *Runtime) ensureConnextLicense(install internalconnext.Install, selectFunc prompt.SelectFunc, inputFunc func(string) (string, error), skipPreflight bool) error {
	confirm := internalconnext.ConfirmationFromSelector(selectFunc)
	if os.Getenv("RTI_LICENSE_FILE") != "" {
		if skipPreflight {
			return nil
		}
		return internalconnext.PrecheckEnvironmentLicense(confirm, runtime.Out)
	}
	// An explicit environment override must be unset to choose another license.
	// For files being copied, let users leave feature warnings for the full menu.
	if selectFunc != nil {
		baseConfirm := confirm
		confirm = internalconnext.ConfirmFunc(func(request internalconnext.Confirmation) (bool, error) {
			if request.Kind != internalconnext.ConfirmLicenseFeatures {
				return baseConfirm.Confirm(request)
			}
			choices := append(request.Choices(), internalconnext.DeclineManagedLicenseLabel)
			choice, err := selectFunc(request.Message, choices, choices[0])
			if err == nil && choice == internalconnext.DeclineManagedLicenseLabel {
				return false, errChooseAnotherConnextLicense
			}
			return choice == request.AcceptLabel, err
		})
	}
	managed := internalconnext.IsManagedInstallation(install)
	if managed {
		available, err := internalconnext.ProvisionManagedLicense(install, confirm, skipPreflight)
		if err != nil && !errors.Is(err, errChooseAnotherConnextLicense) {
			return err
		}
		if available {
			path, err := internalconnext.SavedLicensePath()
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(runtime.Out, "Using saved Connext license: %s\n", path)
			if skipPreflight {
				return nil
			}
			inspection, err := internalconnext.InspectManagedLicense(install)
			if err != nil {
				return err
			}
			internalconnext.WarnLicenseExpiration(inspection.Contents, runtime.Out)
			return nil
		}
	} else if !internalconnext.IsLicenseManaged(install) {
		return nil
	} else if internalconnext.HasLicenseAvailable(install) {
		if skipPreflight {
			return nil
		}
		return internalconnext.PrecheckLicenseFile(install, runtime.Out)
	}
	if selectFunc == nil {
		return common.UserError{Message: fmt.Sprintf("Connext Pro at %s is license-managed and no license file was found. Run rticloud in an interactive terminal, or run rticloud license use <path> or rticloud license refresh.", install.Path)}
	}
	message := fmt.Sprintf("Choose a Connext license for %s.\n\nChoose how to provide a Connext license:", install.Path)
	licensePath := internalconnext.LicenseFilePath(install)
	if managed {
		var err error
		licensePath, err = internalconnext.SavedLicensePath()
		if err != nil {
			return err
		}
	}
	for {
		selected, err := selectFunc(message, []string{downloadConnextLicenseLabel, enterConnextLicensePathLabel, manualDownloadConnextLicenseLabel, cancelConnextLicenseLabel}, "")
		if err != nil {
			return err
		}
		switch selected {
		case enterConnextLicensePathLabel:
			if inputFunc == nil {
				return clierror.InputRequired("Enter the path to an existing Connext license file in an interactive terminal.", "provide_connext_license_path")
			}
			for {
				path, err := inputFunc("Path to Connext license file")
				if err != nil {
					return err
				}
				imported, err := internalconnext.ImportLicenseFile(install, path, confirm, skipPreflight)
				if errors.Is(err, internalconnext.ErrLicenseSourceUnreadable) {
					_, _ = fmt.Fprintln(runtime.Out, err)
					continue
				}
				if errors.Is(err, errChooseAnotherConnextLicense) {
					break
				}
				if err != nil {
					return err
				}
				if imported {
					_, _ = fmt.Fprintf(runtime.Out, "Connext license saved to %s\n", licensePath)
					if managed {
						_, _ = fmt.Fprintf(runtime.Out, "Using saved Connext license: %s\n", licensePath)
					}
					return nil
				}
				break
			}
		case manualDownloadConnextLicenseLabel:
			if managed {
				return common.UserError{Message: fmt.Sprintf("Download your license from %s, then run:\n  rticloud license use <downloaded-license-path>\nThen rerun this command.\nOriginal user files and installation licenses are preserved.", evaluationLicenseURL)}
			}
			_, _ = fmt.Fprint(runtime.Out, gateway.RenderKeyValuePanel("• Manually download Connext license:", []gateway.KeyValueRow{
				{Key: "Step 1", Value: "Open the evaluation license page:"},
				{Value: tui.StyleLink(evaluationLicenseURL)},
				{Key: "Step 2", Value: "Download the license file."},
				{Key: "Step 3", Value: fmt.Sprintf("Copy the license file to %s", licensePath)},
			}))
			return common.UserError{Message: fmt.Sprintf("Copy the license file to %s, then rerun this command.", licensePath)}
		case downloadConnextLicenseLabel:
			if runtime.License == nil {
				return fmt.Errorf("Connext license download is not configured")
			}
			licenseContent, err := runtime.License.DownloadLicense(nil)
			if err != nil {
				return common.UserError{Message: fmt.Sprintf("Connext license download failed: %v", err), Cause: err}
			}
			if err := internalconnext.ValidateReplacementLicense(licenseContent); err != nil {
				return err
			}
			if err := internalconnext.WriteLicenseFile(install, licenseContent, confirm); err != nil {
				if errors.Is(err, errChooseAnotherConnextLicense) {
					continue
				}
				return fmt.Errorf("saving Connext license to %s: %w", licensePath, err)
			}
			_, _ = fmt.Fprintf(runtime.Out, "Connext license saved to %s\n", licensePath)
			if managed {
				_, _ = fmt.Fprintf(runtime.Out, "Using saved Connext license: %s\n", licensePath)
			}
			return nil
		default:
			return common.UserError{Message: "Connext license download cancelled."}
		}
	}
}
