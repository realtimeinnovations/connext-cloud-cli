// Copyright (c) 2026 Real-Time Innovations, Inc.  All rights reserved.
// No duplications, whole or partial, manual or electronic, may be made
// without express written permission.  Any such copies, or revisions thereof,
// must display this notice unaltered.
// This code contains trade secrets of Real-Time Innovations, Inc.

package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/realtimeinnovations/connext-cloud-cli/app"
	"github.com/realtimeinnovations/connext-cloud-cli/commands"
	"github.com/realtimeinnovations/connext-cloud-cli/common"
	"github.com/realtimeinnovations/connext-cloud-cli/edgesyncagent"
	"github.com/realtimeinnovations/connext-cloud-cli/gateway"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/clierror"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/fileoutput"
	"github.com/realtimeinnovations/connext-cloud-cli/internal/update"
	"github.com/spf13/cobra"
)

const commandGroupAnnotation = "rticloud.commandGroup"

// slotResolutionNote is embedded in --url and --output flag descriptions to
// document when the value is auto-resolved from the local store.
const slotResolutionNote = "when --service, --domain-tpl-id, --participant-tpl-id and --deployment-name are set"

var rootCommandGroups = []string{
	"Connect to Connext Cloud",
	"Manage Connext Cloud",
	"Setup",
}

const rootGettingStarted = `
Get Started:
  Configure your region:
    rticloud configure
    rticloud configure --region us-east-2

  Sign in using your browser:
    rticloud login

  Device login and service-account API keys are also available.
  Run 'rticloud login -h' for authentication options and examples.
`

func Execute(argv []string, out io.Writer, errOut io.Writer, runtime *app.Runtime) error {
	root := newRootCommand(runtime)
	root.SetArgs(argv)
	root.SetOut(out)
	root.SetErr(errOut)
	invoked := false
	prepareCommands(root, runtime, &invoked)
	executed, err := root.ExecuteC()
	if err != nil {
		return executionFailure(err, requestsJSON(argv), invoked)
	}
	if executed.CommandPath() == "rticloud doctor" {
		return nil
	}
	nonInteractive, _ := root.PersistentFlags().GetBool("non-interactive")
	if !nonInteractive && !requestsJSON(argv) {
		notifyUpdate(argv, runtime, errOut)
	}
	return nil
}

func newRootCommand(runtime *app.Runtime) *cobra.Command {
	var versionFlag bool
	root := &cobra.Command{
		Use:           "rticloud [command]",
		Short:         "RTI Connext Cloud CLI",
		Long:          "RTI Connext Cloud CLI.",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, cmdArgs []string) error {
			if versionFlag {
				_, _ = fmt.Fprint(cmd.OutOrStdout(), app.VersionString())
				return nil
			}
			return cmd.Help()
		},
	}
	root.Flags().BoolVar(&versionFlag, "version", false, "Print version and build metadata")
	root.PersistentFlags().Bool("non-interactive", false, "Disable prompts, browser actions and automatic update checks")
	root.SetHelpFunc(groupedRootHelp)

	root.AddCommand(
		groupCommand(newConfigureCommand(runtime), "Setup"),
		groupCommand(newDoctorCommand(runtime), "Setup"),
		groupCommand(newLoginCommand(runtime), "Setup"),
		groupCommand(newLogoutCommand(runtime), "Setup"),
		groupCommand(newPrintAccessTokenCommand(runtime), "Setup"),
		groupCommand(newRuntimeCommand(runtime), "Setup"),
		groupCommand(newUpdateCommand(runtime), "Setup"),
		groupCommand(newDatabusCommand(runtime), "Manage Connext Cloud"),
		groupCommand(newObservabilityCommand(runtime), "Manage Connext Cloud"),
		groupCommand(newNetworkCommand(runtime), "Manage Connext Cloud"),
		groupCommand(newLicenseCommand(runtime), "Manage Connext Cloud"),
		groupCommand(newEdgeProvisioningCommand(runtime), "Manage Connext Cloud"),
		groupCommand(newEdgeSyncCommand(runtime), "Connect to Connext Cloud"),
		groupCommand(newGatewayCommand(runtime), "Connect to Connext Cloud"),
		groupCommand(newSpyCommand(runtime), "Connect to Connext Cloud"),
	)
	return root
}

func notifyUpdate(argv []string, runtime *app.Runtime, errOut io.Writer) {
	if runtime == nil || runtime.Updater == nil || shouldSkipUpdateNotification(argv) {
		return
	}
	runtime.Updater.ErrOut = errOut
	runtime.Updater.Notify(context.Background(), errOut)
}

func shouldSkipUpdateNotification(argv []string) bool {
	if len(argv) == 0 {
		return true
	}
	for _, arg := range argv {
		if arg == "-h" || strings.HasPrefix(arg, "--help") || strings.HasPrefix(arg, "--version") {
			return true
		}
	}
	if argv[0] == "doctor" || argv[0] == "update" || argv[0] == "runtime" || argv[0] == "completion" || argv[0] == "help" {
		return true
	}
	return false
}

func groupCommand(cmd *cobra.Command, group string) *cobra.Command {
	if cmd.Annotations == nil {
		cmd.Annotations = map[string]string{}
	}
	cmd.Annotations[commandGroupAnnotation] = group
	return cmd
}

func groupedRootHelp(cmd *cobra.Command, _ []string) {
	if cmd.HasParent() {
		defaultHelp(cmd)
		return
	}
	out := cmd.OutOrStdout()
	if cmd.Long != "" {
		_, _ = fmt.Fprintln(out, cmd.Long)
	} else if cmd.Short != "" {
		_, _ = fmt.Fprintln(out, cmd.Short)
	}
	_, _ = fmt.Fprintf(out, "\nUsage:\n  %s\n", cmd.UseLine())
	_, _ = fmt.Fprint(out, rootGettingStarted)
	for _, group := range rootCommandGroups {
		commands := visibleCommandsInGroup(cmd.Commands(), group)
		if len(commands) == 0 {
			continue
		}
		_, _ = fmt.Fprintf(out, "\n%s:\n", group)
		printCommandList(out, commands)
	}
	if flags := strings.TrimRight(cmd.NonInheritedFlags().FlagUsages(), "\n"); flags != "" {
		_, _ = fmt.Fprintf(out, "\nFlags:\n%s\n", flags)
	}
	if flags := strings.TrimRight(cmd.InheritedFlags().FlagUsages(), "\n"); flags != "" {
		_, _ = fmt.Fprintf(out, "\nGlobal Flags:\n%s\n", flags)
	}
	_, _ = fmt.Fprintf(out, "\nUse '%s <command> -h' for options, output formats, and examples.\n", cmd.CommandPath())
}

func visibleCommandsInGroup(commands []*cobra.Command, group string) []*cobra.Command {
	matches := make([]*cobra.Command, 0)
	for _, cmd := range commands {
		if cmd.IsAvailableCommand() && cmd.Annotations[commandGroupAnnotation] == group {
			matches = append(matches, cmd)
		}
	}
	return matches
}

func defaultHelp(cmd *cobra.Command) {
	out := cmd.OutOrStdout()
	if cmd.Long != "" {
		_, _ = fmt.Fprintln(out, cmd.Long)
	} else if cmd.Short != "" {
		_, _ = fmt.Fprintln(out, cmd.Short)
	}
	_, _ = fmt.Fprintf(out, "\nUsage:\n  %s\n", cmd.UseLine())
	if examples := strings.TrimRight(cmd.Example, "\n"); examples != "" {
		_, _ = fmt.Fprintf(out, "\nExamples:\n%s\n", examples)
	}
	if cmd.HasAvailableSubCommands() {
		_, _ = fmt.Fprintln(out, "\nAvailable Commands:")
		printCommandList(out, visibleCommands(cmd.Commands()))
	}
	if flags := strings.TrimRight(cmd.NonInheritedFlags().FlagUsages(), "\n"); flags != "" {
		_, _ = fmt.Fprintf(out, "\nFlags:\n%s\n", flags)
	}
	if flags := strings.TrimRight(cmd.InheritedFlags().FlagUsages(), "\n"); flags != "" {
		_, _ = fmt.Fprintf(out, "\nGlobal Flags:\n%s\n", flags)
	}
	if cmd.HasAvailableSubCommands() {
		_, _ = fmt.Fprintf(out, "\nUse '%s <command> -h' for options, output formats, and examples.\n", cmd.CommandPath())
	}
}

func visibleCommands(commands []*cobra.Command) []*cobra.Command {
	visible := make([]*cobra.Command, 0)
	for _, cmd := range commands {
		if cmd.IsAvailableCommand() {
			visible = append(visible, cmd)
		}
	}
	return visible
}

func printCommandList(out io.Writer, commands []*cobra.Command) {
	width := 0
	for _, cmd := range commands {
		if len(cmd.Name()) > width {
			width = len(cmd.Name())
		}
	}
	for _, cmd := range commands {
		_, _ = fmt.Fprintf(out, "  %-*s  %s\n", width, cmd.Name(), cmd.Short)
	}
}

// resolveNodeOutput returns the node-scoped Connext artifacts directory (with a
// trailing separator so resolveOutputPath treats it as a directory) when the
// slot is fully identified and the caller did not supply an explicit --output.
// Identity and permissions are node-scoped. Falls back to the caller-supplied
// value (including "") in all other cases.
func resolveNodeOutput(rt *app.Runtime, service, domainID, participantID, serial, output string) string {
	if output != "" || rt == nil || rt.EdgeStore == nil ||
		service == "" || domainID == "" || participantID == "" || serial == "" {
		return output
	}
	return rt.EdgeStore.NodeDir(service, domainID, participantID, serial) + string(os.PathSeparator)
}

// resolveDomainOutput returns the domain-scoped Connext artifacts directory.
// PSK and CRL are shared by every participant in the domain.
func resolveDomainOutput(rt *app.Runtime, service, domainID, output string) string {
	if output != "" || rt == nil || rt.EdgeStore == nil ||
		service == "" || domainID == "" {
		return output
	}
	return rt.EdgeStore.DomainDir(service, domainID) + string(os.PathSeparator)
}

// resolveMTLSOutput returns the node-scoped mTLS directory (renew-cert writes
// node.crt and ca-chain.crt here).
func resolveMTLSOutput(rt *app.Runtime, service, domainID, participantID, serial, output string) string {
	if output != "" || rt == nil || rt.EdgeStore == nil ||
		service == "" || domainID == "" || participantID == "" || serial == "" {
		return output
	}
	return rt.EdgeStore.NodeAgentDir(service, domainID, participantID, serial) + string(os.PathSeparator)
}

// resolveConnextURL returns the device endpoint URL from the local store when
// --url is not set.  All three of --service, --domain-tpl-id, and
// --participant-tpl-id must be set for a store lookup to proceed; otherwise the
// caller-supplied value (including "") is returned unchanged.
//
// If the requested slot has no node_url but other enrolled slots exist under
// the serial, returns an actionable error listing them.
func resolveConnextURL(rt *app.Runtime, serial, service, domainID, participantID, rawURL string) (string, error) {
	if rawURL != "" || service == "" || domainID == "" || participantID == "" || rt == nil || rt.EdgeStore == nil {
		return rawURL, nil
	}
	if serial == "" {
		return "", argumentError("--deployment-name is required when using --service and --participant-tpl-id without --url")
	}
	if u := rt.EdgeStore.ResolveNodeURL(service, domainID, participantID, serial); u != "" {
		return u, nil
	}
	// Requested node has no node_url; list enrolled nodes for diagnosis.
	others := rt.EdgeStore.ListNodesWithURL()
	if len(others) > 0 {
		var sb strings.Builder
		fmt.Fprintf(&sb, "no enrolled node for service %q / domain %q / participant %q / deployment name %s.\n\tfound instead:", service, domainID, participantID, serial)
		for _, ni := range others {
			ts := ""
			if !ni.EnrolledAt.IsZero() {
				ts = "  (enrolled " + ni.EnrolledAt.UTC().Format(time.RFC3339) + ")"
			}
			fmt.Fprintf(&sb, "\n\t  --service %s --domain-tpl-id %s --participant-tpl-id %s --deployment-name %s%s",
				ni.Service, ni.Domain, ni.Participant, ni.Node, ts)
		}
		return "", argumentError("%s", sb.String())
	}
	return "", argumentError("--url is required (node_url not found in store at %s)",
		rt.EdgeStore.NodeURLPath(service, domainID, participantID, serial))
}

// campaignTokenClaims decodes the payload of a JWT and returns its claims as a
// map.  Returns nil on any error.
//
// SECURITY: the signature is NOT verified here — only the base64url payload is
// decoded.  The returned claims are therefore UNTRUSTED and must only be used
// for convenience (e.g. defaulting the device URL).  Never make an
// authorization decision on them client-side; the server re-validates the
// signed token on enrollment.
func campaignTokenClaims(token string) map[string]any {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil
	}
	// JWT payload uses raw base64url encoding (no padding).
	decoded, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	var claims map[string]any
	if err := json.Unmarshal(decoded, &claims); err != nil {
		return nil
	}
	return claims
}

// claimString extracts a string value from a JWT claims map using the
// "https://devices.cloud.rti.com/<key>" namespace prefix.
func claimString(claims map[string]any, key string) string {
	const ns = "https://devices.cloud.rti.com/"
	v, _ := claims[ns+key].(string)
	return v
}

func parentCommand(use string, short string) *cobra.Command {
	return &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, cmdArgs []string) error {
			return cmd.Help()
		},
	}
}

func argumentError(format string, args ...any) error {
	return &clierror.Error{Code: clierror.CodeInvalidArgument, Message: fmt.Sprintf(format, args...)}
}

func jsonParentCommand(use, short string) *cobra.Command {
	cmd := parentCommand(use, short)
	cmd.Long = short + `.

Formatting:
  --format json emits one versioned result on stdout or a structured error on
  stderr. JSON mode disables prompts and automatic update checks.`
	cmd.PersistentFlags().String("format", "", "Output format: text or json (JSON disables interaction)")
	return cmd
}

func newConfigureCommand(runtime *app.Runtime) *cobra.Command {
	var region string
	var getRegion bool
	cmd := &cobra.Command{
		Use:   "configure",
		Short: "Configure CLI region settings",
		Example: `  # Choose a region interactively
  rticloud configure

  # Configure a region without prompts
  rticloud configure --region us-east-2 --non-interactive

  # Show the current region
  rticloud configure --get-region`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if region != "" && getRegion {
				return argumentError("exactly one of --region or --get-region is allowed")
			}
			_, err := runtime.Config.ConfigureRegion(region, getRegion, os.Stdin, cmd.OutOrStdout())
			return err
		},
	}
	cmd.Flags().StringVar(&region, "region", "", "Region to configure")
	cmd.Flags().BoolVar(&getRegion, "get-region", false, "Print the configured region")
	return cmd
}

func newLoginCommand(runtime *app.Runtime) *cobra.Command {
	var device bool
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Login to Connext Cloud",
		Long: `Sign in to Connext Cloud. Configure your region first with 'rticloud configure'.

Browser Login:
  Opens your browser to complete sign-in and saves the access token
  for subsequent commands.

Device Login:
  Use --device to display an authorization URL and code, then wait for approval.
  You can complete authorization in a browser on another device.
  The CLI also attempts to open the local browser automatically.

API Key Authentication:
  Create a service-account API key at:
    https://cloud.rti.com/dashboard/service-accounts

  Set CONNEXT_CLOUD_API_KEY in your environment, then run commands directly.
  No separate login command is required.

Credential Selection:
  Commands reuse a valid saved access token first. If none is available,
  they authenticate using CONNEXT_CLOUD_API_KEY. Otherwise, they may start
  browser login unless --non-interactive is set.

  Saved access tokens are reused until they expire. --non-interactive requires
  existing credentials or an API key and blocks both browser and device login.`,
		Example: `  # Sign in using your browser
  rticloud login

  # Approve sign-in from a browser on another device
  rticloud login --device

  # With CONNEXT_CLOUD_API_KEY already set, run commands directly
  rticloud databus list --non-interactive`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if device {
				_, err := runtime.Auth.LoginWithDeviceFlow()
				return err
			}
			_, err := runtime.Auth.Login()
			return err
		},
	}
	cmd.Flags().BoolVar(&device, "device", false, "Sign in using an authorization URL and code (supports remote approval)")
	return cmd
}

func newLogoutCommand(runtime *app.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Logout from Connext Cloud",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runtime.Logout()
		},
	}
}

func newPrintAccessTokenCommand(runtime *app.Runtime) *cobra.Command {
	return &cobra.Command{
		Use:   "print-access-token",
		Short: "Print the current access token",
		Long: `Print the current access token for use by another command.

This command never starts an interactive login. Run 'rticloud login' first,
or set CONNEXT_CLOUD_API_KEY to authenticate with a service account.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			token, err := runtime.Auth.GetAccessTokenForPrint()
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), token)
			return err
		},
	}
}

func newUpdateCommand(runtime *app.Runtime) *cobra.Command {
	var checkOnly bool
	var force bool
	cmd := &cobra.Command{
		Use:   "update",
		Short: "Update rticloud to the latest release",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runtime.RunUpdate(cmd.Context(), cmd.OutOrStdout(), cmd.ErrOrStderr(), update.Options{CheckOnly: checkOnly, Force: force})
		},
	}
	cmd.Flags().BoolVar(&checkOnly, "check", false, "Check whether an update is available without installing it")
	cmd.Flags().BoolVar(&force, "force", false, "Install the latest release even if versions match")
	return cmd
}

func newRuntimeCommand(runtime *app.Runtime) *cobra.Command {
	cmd := parentCommand("runtime", "Manage the Connext runtime used by Gateway and Spy")
	cmd.Use = "runtime [command]"

	updateCmd := &cobra.Command{
		Use:   "update",
		Short: "Install or select the recommended Connext runtime",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runtime.RunRuntimeUpdate(cmd.Context(), cmd.OutOrStdout())
		},
	}
	uninstallCmd := &cobra.Command{
		Use:   "uninstall <version>",
		Short: "Release rticloud's ownership of a Connext runtime",
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
				return argumentError("expected exactly one runtime version argument, for example: rticloud runtime uninstall 7.7.0.1")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return runtime.RunRuntimeUninstall(args[0], cmd.OutOrStdout())
		},
	}
	cmd.AddCommand(updateCmd, uninstallCmd)
	return cmd
}

func newDatabusCommand(runtime *app.Runtime) *cobra.Command {
	cmd := parentCommand("databus", "Manage Databuses")
	cmd.Use = "databus [command]"
	cmd.Long = `Manage Databuses.

Formatting:
  Databus resource commands support --format json, which emits one versioned
  result on stdout or a structured error on stderr. JSON mode disables prompts
  and automatic update checks. app create/delete and app client list/revoke
  also support JSON mode; app get and app client register retain their output.
  list also supports --short for compact output; it cannot be combined with JSON.`
	cmd.Example = `  # List Databuses as structured JSON
  rticloud databus list --format json

  # List Databuses in compact form
  rticloud databus list --short

  # Inspect creation options and examples
  rticloud databus create -h`
	cmd.PersistentFlags().String("format", "", "Output format for supported commands: text or json (JSON disables interaction)")

	{ // create
		var name, obsService, networkName string
		var replicas int
		var nonSecure bool
		c := &cobra.Command{
			Use:   "create",
			Short: "Create a Databus",
			Long: `Create a Databus and wait until its status is active.

Formatting:
  --format json emits the completed resource in a versioned JSON result.
  Progress text is omitted and interaction is disabled.
  Failed creation or an unexpected terminal state returns a nonzero exit code.`,
			Example: `  # Create a secure Databus with the default replica count
  rticloud databus create --name demo

  # Return the completed resource as structured JSON
  rticloud databus create --name demo --format json`,
			Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return &clierror.Error{Code: clierror.CodeInvalidArgument, Message: "--name is required"}
				}
				if replicas < 1 {
					return &clierror.Error{Code: clierror.CodeInvalidArgument, Message: "--replicas must be greater than zero"}
				}
				return runtime.Commands.CreateDatabus(name, replicas, obsService, networkName, !nonSecure)
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		c.Flags().IntVar(&replicas, "replicas", 2, "Number of replicas")
		c.Flags().StringVar(&obsService, "observability-service", "", "Observability Service to link")
		c.Flags().StringVar(&networkName, "network-name", "", "Network name")
		c.Flags().BoolVar(&nonSecure, "non-secure", false, "Create a non-secure Databus")
		cmd.AddCommand(c)
	}

	{ // list
		var short bool
		c := &cobra.Command{
			Use:   "list",
			Short: "List Databuses",
			Long: `List Databuses, excluding Observability Services.

Formatting:
  The default output includes full Databus details formatted as JSON.
  --format json wraps it in a versioned result and disables interaction.
  --short prints compact resource names and kinds; it cannot be combined with JSON.`,
			Example: `  # List Databuses with full details
  rticloud databus list

  # Print compact names and kinds
  rticloud databus list --short

  # Emit a versioned JSON result without prompts
  rticloud databus list --format json`,
			Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				return runtime.Commands.ListDatabuses(short)
			},
		}
		c.Flags().BoolVar(&short, "short", false, "Print compact output")
		cmd.AddCommand(c)
	}

	{ // query
		var name string
		c := &cobra.Command{
			Use:   "query",
			Short: "Show Databus details",
			Long: `Show Databus details.

Formatting:
  The default output is the API response formatted as JSON.
  --format json wraps it in a versioned result and disables interaction.`,
			Example: `  # Show Databus details
  rticloud databus query --name demo

  # Emit a versioned JSON result
  rticloud databus query --name demo --format json`,
			Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return &clierror.Error{Code: clierror.CodeInvalidArgument, Message: "--name is required"}
				}
				return runtime.Commands.QueryDatabus(name)
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		cmd.AddCommand(c)
	}

	{ // delete
		var name string
		c := &cobra.Command{
			Use:   "delete",
			Short: "Delete a Databus",
			Long: `Delete a Databus and wait until its absence is confirmed.

Formatting:
  --format json emits the resource name and status "deleted" in a versioned result.
  Progress text is omitted and interaction is disabled.
  Failed deletion or an unconfirmed outcome returns a nonzero exit code.`,
			Example: `  # Delete a Databus and wait for completion
  rticloud databus delete --name demo

  # Return structured confirmation of deletion
  rticloud databus delete --name demo --format json`,
			Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return &clierror.Error{Code: clierror.CodeInvalidArgument, Message: "--name is required"}
				}
				return runtime.Commands.DeleteDatabus(name)
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		cmd.AddCommand(c)
	}

	{ // disable
		var name string
		c := &cobra.Command{
			Use:   "disable",
			Short: "Disable a Databus",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				return runtime.Commands.UpdateDatabusStatus(name, "disable")
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		cmd.AddCommand(c)
	}

	{ // resume
		var name string
		c := &cobra.Command{
			Use:   "resume",
			Short: "Resume a Databus",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				return runtime.Commands.UpdateDatabusStatus(name, "resume")
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		cmd.AddCommand(c)
	}

	{ // set-observability
		var name, service string
		var unlink bool
		c := &cobra.Command{
			Use:   "set-observability",
			Short: "Link or unlink an Observability Service",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				if (service == "") == !unlink {
					return argumentError("exactly one of --service or --unlink is required")
				}
				var svc any = service
				if unlink {
					svc = nil
				}
				return runtime.Commands.UpdateObservabilityLink(name, svc)
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		c.Flags().StringVar(&service, "service", "", "Observability Service to link")
		c.Flags().BoolVar(&unlink, "unlink", false, "Unlink the current Observability Service")
		cmd.AddCommand(c)
	}

	{ // update-filters
		var name, filters string
		c := &cobra.Command{
			Use:   "update-filters",
			Short: "Update Databus filters",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				if filters == "" {
					return argumentError("--filters is required")
				}
				return runtime.Commands.UpdateFilters(name, filters)
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		c.Flags().StringVar(&filters, "filters", "", "Databus filters")
		cmd.AddCommand(c)
	}

	{ // add-user
		var name, email string
		c := &cobra.Command{
			Use:   "add-user",
			Short: "Add a Databus user",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				if email == "" {
					return argumentError("--email is required")
				}
				return runtime.Commands.AddUserToDatabus(name, email)
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		c.Flags().StringVar(&email, "email", "", "User email")
		cmd.AddCommand(c)
	}

	{ // remove-user
		var name, email string
		c := &cobra.Command{
			Use:   "remove-user",
			Short: "Remove a Databus user",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				if email == "" {
					return argumentError("--email is required")
				}
				return runtime.Commands.RemoveUserFromDatabus(name, email)
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		c.Flags().StringVar(&email, "email", "", "User email")
		cmd.AddCommand(c)
	}

	cmd.AddCommand(newApplicationCommand(runtime))
	cmd.AddCommand(newTopicCommand(runtime))

	return cmd
}

func newTopicCommand(runtime *app.Runtime) *cobra.Command {
	cmd := parentCommand("topic", "Inspect discovered Databus topics")

	{
		var name string
		c := &cobra.Command{
			Use:   "list",
			Short: "List discovered topics",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				return runtime.Commands.ListTopics(name)
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		cmd.AddCommand(c)
	}

	{
		var name, topicName string
		var typeXML bool
		c := &cobra.Command{
			Use:   "get",
			Short: "Show a discovered topic schema",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				if topicName == "" {
					return argumentError("--topic is required")
				}
				return runtime.Commands.GetTopic(name, topicName, typeXML)
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		c.Flags().StringVar(&topicName, "topic", "", "Exact DDS topic name")
		c.Flags().BoolVar(&typeXML, "type-xml", false, "Print raw Type XML")
		cmd.AddCommand(c)
	}

	return cmd
}

func newObservabilityCommand(runtime *app.Runtime) *cobra.Command {
	cmd := jsonParentCommand("observability", "Manage Observability Services")
	cmd.Long += "\n  create waits for active; delete waits for confirmed absence.\n  --short cannot be combined with --format json."
	cmd.Example = "  rticloud observability list --format json\n  rticloud observability create --name demo-obs --format json"

	{ // create
		var name, networkName string
		var nonSecure bool
		c := &cobra.Command{
			Use:   "create",
			Short: "Create an Observability Service",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				return runtime.Commands.CreateObsService(name, networkName, !nonSecure)
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		c.Flags().StringVar(&networkName, "network-name", "", "Network name")
		c.Flags().BoolVar(&nonSecure, "non-secure", false, "Create a non-secure Observability Service")
		cmd.AddCommand(c)
	}

	{ // list
		var short bool
		c := &cobra.Command{
			Use:   "list",
			Short: "List Observability Services",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				return runtime.Commands.ListObservabilityServices(short)
			},
		}
		c.Flags().BoolVar(&short, "short", false, "Print compact output")
		cmd.AddCommand(c)
	}

	for _, sub := range []struct {
		use, short, action string
	}{
		{"query", "Show Observability Service details", "query"},
		{"delete", "Delete an Observability Service", "delete"},
		{"disable", "Disable an Observability Service", "disable"},
		{"resume", "Resume an Observability Service", "resume"},
	} {
		sub := sub
		var name string
		c := &cobra.Command{
			Use:   sub.use,
			Short: sub.short,
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				switch sub.action {
				case "query":
					return runtime.Commands.QueryObservabilityService(name)
				case "delete":
					return runtime.Commands.DeleteObservabilityService(name)
				default:
					return runtime.Commands.UpdateDatabusStatus(name, sub.action)
				}
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		cmd.AddCommand(c)
	}

	return cmd
}

func newApplicationCommand(runtime *app.Runtime) *cobra.Command {
	cmd := parentCommand("app", "Manage Databus applications")
	cmd.Long = `Manage Databus applications.

Cloud application flow:
  1. For a secured application, use app client register to download a runnable
     bundle with generated QoS, types, and client credentials.
  2. Extract ZIP downloads and customize the root application XML and Python.
  3. Use app get --generated --target-dir <bundle-directory> to refresh QoS
     and types while preserving your example edits and security files.

  app get --example downloads the full example as a directory; --zip downloads
  an example archive. These downloads contain no credentials. Unsecured
  applications can run them directly; secured applications need registration.
  Use app get --qos or --types to refresh one generated artifact.

Formatting:
  create and delete support --format json for versioned results and errors.
  JSON mode disables interaction. get retains its existing file output.`
	cmd.Example = `  # Secured application: register a client and download the full bundle
  rticloud databus app client register --name demo --app-name shapes --client-id shapes-1 --gen-private-key --zip

  # Refresh generated QoS and types in the extracted bundle
  rticloud databus app get --name demo --app-name shapes --generated --target-dir ./demo-shapes-shapes-1

  # Download an example ZIP without client credentials
  rticloud databus app get --name demo --app-name shapes --zip`

	{ // create
		var name, appName, kind, configFile string
		var port int
		c := &cobra.Command{
			Use:     "create",
			Short:   "Create a Databus application",
			Example: "  rticloud databus app create --name demo --app-name subscriber --format json",
			Args:    cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				if appName == "" {
					return argumentError("--app-name is required")
				}
				if configFile != "" && cmd.Flags().Changed("kind") {
					return argumentError("--kind cannot be used with --config")
				}
				if configFile == "" && kind != "app" && kind != "gateway" && kind != "observability-collector" {
					return argumentError("invalid --kind %q; expected app, gateway, or observability-collector", kind)
				}
				return runtime.Commands.CreateApplication(name, appName, port, kind, configFile, cmd.Flags().Changed("port"))
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		c.Flags().StringVar(&appName, "app-name", "", "Application name")
		c.Flags().IntVar(&port, "port", 7777, "Local port")
		c.Flags().StringVar(&kind, "kind", "app", "Application kind: app, gateway, or observability-collector")
		c.Flags().StringVar(&configFile, "config", "", "Path to application configuration JSON file")
		cmd.AddCommand(c)
	}

	{ // get
		var name, appName, output, targetDir string
		var example, force, manifest, zipOutput, qos, types, generated bool
		c := &cobra.Command{
			Use:   "get",
			Short: "Download application artifacts or refresh generated QoS and types",
			Long: `Download application artifacts or refresh an existing cloud application bundle.

For cloud applications, get downloads generated QoS and types by default.
--qos and --types select one artifact; --example also downloads editable XML,
Python, README, and a manifest; --zip packages the full example as an archive.

Use --target-dir to refresh an existing bundle. Generated files are replaced;
example edits and security files are preserved. --example --force explicitly
replaces editable examples.

get does not issue or download client credentials. For a runnable secured
bundle, use app client register --gen-private-key, optionally with --zip.`,
			Example: `  rticloud databus app get --name demo --app-name shapes --generated --target-dir ./demo-shapes-shapes-1
  rticloud databus app get --name demo --app-name shapes --example --target-dir ./shapes
  rticloud databus app get --name demo --app-name shapes --types --target-dir ./shapes`,
			Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				if appName == "" {
					return argumentError("--app-name is required")
				}
				if output != "" && example {
					return argumentError("--example cannot be used with --output")
				}
				if output != "" && (manifest || zipOutput || qos || types || generated || targetDir != "") {
					return argumentError("--output cannot be combined with artifact flags")
				}
				if zipOutput && (example || manifest || qos || types || generated) {
					return argumentError("--zip cannot be combined with other artifact flags")
				}
				return runtime.Commands.DownloadApplication(name, appName, commands.ApplicationDownloadOptions{
					GenerateExample: example,
					QoS:             qos,
					Types:           types,
					Generated:       generated,
					TargetDir:       targetDir,
					IncludeManifest: manifest,
					ZIP:             zipOutput,
					ForceOverwrite:  force,
					ConfigOutput:    output,
				})
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		c.Flags().StringVar(&appName, "app-name", "", "Application name")
		c.Flags().BoolVar(&example, "example", false, "Download the full example; preserve existing example files unless --force is set")
		c.Flags().StringVarP(&output, "output", "o", "", "Export application configuration JSON to this file")
		c.Flags().BoolVar(&manifest, "manifest", false, "Also write the manager-provided manifest")
		c.Flags().BoolVar(&zipOutput, "zip", false, "Package the full example and generated artifacts as a ZIP")
		c.Flags().BoolVarP(&force, "force", "f", false, "Overwrite existing files")
		c.Flags().BoolVar(&qos, "qos", false, "Refresh only generated QoS")
		c.Flags().BoolVar(&types, "types", false, "Refresh only generated types from the saved snapshot")
		c.Flags().BoolVar(&generated, "generated", false, "Refresh generated QoS and types, preserving examples and credentials (default)")
		c.Flags().StringVar(&targetDir, "target-dir", "", "Bundle directory to download into or refresh")
		cmd.AddCommand(c)
	}

	{ // delete
		var name, appName string
		c := &cobra.Command{
			Use:     "delete",
			Short:   "Delete a Databus application",
			Example: "  rticloud databus app delete --name demo --app-name subscriber --format json",
			Args:    cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				if appName == "" {
					return argumentError("--app-name is required")
				}
				return runtime.Commands.DeleteApplication(name, appName)
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		c.Flags().StringVar(&appName, "app-name", "", "Application name")
		cmd.AddCommand(c)
	}

	cmd.AddCommand(newApplicationClientCommand(runtime))
	return cmd
}

func newApplicationClientCommand(runtime *app.Runtime) *cobra.Command {
	cmd := parentCommand("client", "Manage application clients")
	cmd.Long = `Manage application clients.

Formatting:
  list and revoke support --format json for versioned results and errors.
  JSON mode disables interaction. register retains its existing file output.`
	cmd.Example = "  rticloud databus app client list --name demo --app-name subscriber --format json"

	{ // list
		var name, appName string
		c := &cobra.Command{
			Use:     "list",
			Short:   "List application clients",
			Example: "  rticloud databus app client list --name demo --app-name subscriber --format json",
			Args:    cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				if appName == "" {
					return argumentError("--app-name is required")
				}
				return runtime.Commands.ListAppClients(name, appName)
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		c.Flags().StringVar(&appName, "app-name", "", "Application template name")
		cmd.AddCommand(c)
	}

	{ // register
		var name, appName, clientID, csrFile, targetDir string
		var genPrivateKey, force, zipOutput bool
		c := &cobra.Command{
			Use:   "register",
			Short: "Register a client and download its bundle with credentials",
			Long: `Register a client and download its application bundle with security credentials.

For a cloud application, the bundle contains editable XML and Python examples,
a README, a manifest, generated QoS and types, and credentials under
generated/security/. The default output is a directory named
<databus>-<application>-<client-id>. --target-dir selects a different bundle
directory. With --zip, it selects the folder containing the named archive.

Use --gen-private-key to generate the client's private key and CSR, or --csr-file
to supply your own CSR. When supplying a CSR, keep its matching private key.

After customizing the example, use app get --generated --target-dir <bundle-directory>
to refresh QoS and types while preserving your edits and credentials.`,
			Example: `  rticloud databus app client register --name demo --app-name shapes --client-id shapes-1 --gen-private-key --target-dir ./shapes
  rticloud databus app get --name demo --app-name shapes --generated --target-dir ./shapes`,
			Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				if appName == "" {
					return argumentError("--app-name is required")
				}
				if clientID == "" {
					return argumentError("--client-id is required")
				}
				if (csrFile == "") == !genPrivateKey {
					return argumentError("exactly one of --csr-file or --gen-private-key is required")
				}
				return runtime.Commands.RegisterAppClientWithOptions(name, appName, clientID, commands.ApplicationRegistrationOptions{CSRFile: csrFile, TargetDir: targetDir, GeneratePrivateKey: genPrivateKey, ForceOverwrite: force, ZIP: zipOutput})
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		c.Flags().StringVar(&appName, "app-name", "", "Application template name")
		c.Flags().StringVar(&clientID, "client-id", "", "Client ID")
		c.Flags().StringVar(&targetDir, "target-dir", "", "Bundle directory, or archive destination folder with --zip")
		c.Flags().StringVar(&csrFile, "csr-file", "", "CSR file")
		c.Flags().BoolVar(&genPrivateKey, "gen-private-key", false, "Generate a private key")
		c.Flags().BoolVar(&zipOutput, "zip", false, "Package application artifacts and security files as a ZIP instead of a directory")
		c.Flags().BoolVarP(&force, "force", "f", false, "Overwrite existing files")
		cmd.AddCommand(c)
	}

	{ // revoke
		var name, appName, clientID string
		c := &cobra.Command{
			Use:     "revoke",
			Short:   "Revoke an application client",
			Example: "  rticloud databus app client revoke --name demo --app-name subscriber --client-id device-1 --format json",
			Args:    cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				if appName == "" {
					return argumentError("--app-name is required")
				}
				if clientID == "" {
					return argumentError("--client-id is required")
				}
				return runtime.Commands.RevokeAppClient(name, appName, clientID)
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		c.Flags().StringVar(&appName, "app-name", "", "Application template name")
		c.Flags().StringVar(&clientID, "client-id", "", "Client ID")
		cmd.AddCommand(c)
	}

	return cmd
}

func newNetworkCommand(runtime *app.Runtime) *cobra.Command {
	cmd := jsonParentCommand("network", "Manage networks")
	cmd.Example = "  rticloud network list --format json"

	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List networks",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runtime.Commands.ListNetworks()
		},
	})

	{ // delete
		var name string
		c := &cobra.Command{
			Use:   "delete",
			Short: "Delete a network",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				return runtime.Commands.DeleteNetwork(name)
			},
		}
		c.Flags().StringVar(&name, "name", "", "Resource name")
		cmd.AddCommand(c)
	}

	return cmd
}

func newLicenseCommand(runtime *app.Runtime) *cobra.Command {
	cmd := jsonParentCommand("license", "Download or select your RTI license file")
	cmd.Long += "\n  get writes the license file and reports its absolute artifact_path in JSON mode."
	cmd.Example = "  rticloud license get --output rti_license.dat --format json"

	{ // get
		var expirationDays int
		var output string
		c := &cobra.Command{
			Use:   "get",
			Short: "Download your RTI license file",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if cmd.Flags().Changed("expiration-days") && expirationDays < 0 {
					return argumentError("expiration-days must be greater than or equal to 0")
				}
				var days *int
				if cmd.Flags().Changed("expiration-days") {
					days = &expirationDays
				}
				return runtime.License.GetLicense(days, output)
			},
		}
		c.Flags().IntVar(&expirationDays, "expiration-days", 0, "License expiration days")
		c.Flags().StringVarP(&output, "output", "o", "rti_license.dat", "Output file")
		cmd.AddCommand(c)
	}

	for _, action := range []string{"use", "refresh"} {
		action := action
		var yes bool
		c := &cobra.Command{
			Use:   action,
			Short: "Refresh the saved Connext license through evaluation.rti.com",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				var path string
				var err error
				if action == "use" {
					path, err = runtime.UseConnextLicense(args[0], yes)
				} else {
					path, err = runtime.RefreshConnextLicense(yes)
				}
				if err != nil {
					return err
				}
				format, _ := cmd.Flags().GetString("format")
				if format == "json" {
					return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"schema_version": "1", "data": map[string]any{"artifact_path": path, "status": "saved"}})
				}
				_, err = fmt.Fprintf(cmd.OutOrStdout(), "Connext license saved to %s\nOriginal user files and installation licenses preserved.\n", path)
				return err
			},
		}
		if action == "use" {
			c.Use, c.Short, c.Args = "use <path>", "Copy a current license into the managed store; preserve the original file", cobra.ExactArgs(1)
		}
		c.Long = c.Short + ". RTI_LICENSE_FILE must be unset. Existing saved licenses require confirmation; --yes authorizes replacement but never skips feature checks. Connext validates signatures and entitlements at runtime."
		c.Flags().BoolVar(&yes, "yes", false, "Authorize replacing an existing saved license")
		cmd.AddCommand(c)
	}
	return cmd
}

func newGatewayCommand(runtime *app.Runtime) *cobra.Command {
	var format string
	var skipPreflight bool
	cmd := &cobra.Command{
		Use:   "gateway",
		Short: "Connect your applications to Connext Cloud",
		Long: `Connect your applications to Connext Cloud.

Formatting:
  The default output uses a live dashboard when supported by the terminal.
  --format text prints plain events instead of the dashboard.
  --non-interactive also selects text output and requires existing project setup.`,
		Example: `  # Connect using the default display
  rticloud gateway

  # Print plain events
  rticloud gateway --format text

  # Show the current project status
  rticloud gateway status`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, cmdArgs []string) error {
			if format != "" && format != "text" {
				return argumentError("invalid --format %q; expected text", format)
			}
			if nonInteractive(cmd) && format == "" {
				format = "text"
			}
			return runtime.RunGateway(format, skipPreflight)
		},
	}
	cmd.Flags().StringVar(&format, "format", "", "Output format: text")
	cmd.Flags().BoolVar(&skipPreflight, "skip-preflight", false, "Skip API and license expiry/feature preflight checks, use existing local .connext artifacts, and accept NDDSHOME without confirmation")
	cmd.AddCommand(
		&cobra.Command{
			Use:   "status",
			Short: "Show the status of the gateway in the current directory",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				return runtime.Gateway.Status()
			},
		},
		&cobra.Command{
			Use:   "reset",
			Short: "Reset the gateway in the current directory",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				return runtime.Gateway.Reset()
			},
		},
		&cobra.Command{
			Use:   "obs",
			Short: "Open the observability dashboard",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				return runtime.Gateway.OpenObservabilityDashboard()
			},
		},
	)
	return cmd
}

func newSpyCommand(runtime *app.Runtime) *cobra.Command {
	var format string
	var skipPreflight bool
	cmd := &cobra.Command{
		Use:   "spy",
		Short: "Inspect Databus topics and samples with RTI DDS Spy",
		Long: `Inspect Databus topics and samples with RTI DDS Spy.

Formatting:
  The default output uses a live dashboard when supported by the terminal.
  --format text prints plain events instead of the dashboard.
  --non-interactive also selects text output and requires existing project setup.`,
		Example: `  # Inspect topics and samples using the default display
  rticloud spy

  # Print plain events
  rticloud spy --format text

  # Show the current project status
  rticloud spy status`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, cmdArgs []string) error {
			if format != "" && format != "text" {
				return argumentError("invalid --format %q; expected text", format)
			}
			if nonInteractive(cmd) && format == "" {
				format = "text"
			}
			return runtime.RunSpy(format, skipPreflight)
		},
	}
	cmd.Flags().StringVar(&format, "format", "", "Output format: text")
	cmd.Flags().BoolVar(&skipPreflight, "skip-preflight", false, "Skip API and license expiry/feature preflight checks, use existing local .connext artifacts, and accept NDDSHOME without confirmation")
	cmd.AddCommand(
		&cobra.Command{
			Use:   "status",
			Short: "Show the status of the spy in the current directory",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				return runtime.Spy.Status()
			},
		},
		&cobra.Command{
			Use:   "reset",
			Short: "Reset the spy in the current directory",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				return runtime.Spy.Reset()
			},
		},
	)
	return cmd
}

// ── Edge Provisioning (parent) ────────────────────────────────────────────────

func newEdgeProvisioningCommand(runtime *app.Runtime) *cobra.Command {
	cmd := jsonParentCommand("edge-provisioning", "Manage Edge Provisioning Services")
	cmd.Long += "\n  Mutations report the target path; creation also includes the backend response.\n  Service creation is reported as accepted; query it to check its current state."
	cmd.Example = "  rticloud edge-provisioning service list --format json"
	cmd.AddCommand(
		newEdgeProvisioningServiceCommand(runtime),
		newEdgeProvisioningGovernanceTemplateCommand(runtime),
		newEdgeProvisioningPermissionsTemplateCommand(runtime),
		newEdgeProvisioningDomainTemplateCommand(runtime),
		newEdgeProvisioningParticipantTemplateCommand(runtime),
		newEdgeProvisioningCampaignCommand(runtime),
		newEdgeProvisioningDeviceCommand(runtime),
	)
	return cmd
}

// ── edge-provisioning service ─────────────────────────────────────────────────

func newEdgeProvisioningServiceCommand(runtime *app.Runtime) *cobra.Command {
	cmd := parentCommand("service", "Manage Provisioning Services")

	{ // list
		c := &cobra.Command{
			Use:   "list",
			Short: "List Provisioning Services",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				return runtime.Commands.ListEdgeSystems()
			},
		}
		cmd.AddCommand(c)
	}

	{ // create
		var name, description string
		c := &cobra.Command{
			Use:   "create",
			Short: "Create a Provisioning Service",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				return runtime.Commands.CreateEdgeSystem(name, description)
			},
		}
		c.Flags().StringVar(&name, "name", "", "Provisioning Service name")
		c.Flags().StringVar(&description, "description", "", "Optional description")
		cmd.AddCommand(c)
	}

	{ // query
		var name string
		c := &cobra.Command{
			Use:   "query",
			Short: "Show Provisioning Service details",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				return runtime.Commands.QueryEdgeSystem(name)
			},
		}
		c.Flags().StringVar(&name, "name", "", "Edge System name or ID")
		cmd.AddCommand(c)
	}

	{ // delete
		var name string
		c := &cobra.Command{
			Use:   "delete",
			Short: "Delete a Provisioning Service",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if name == "" {
					return argumentError("--name is required")
				}
				return runtime.Commands.DeleteEdgeSystem(name)
			},
		}
		c.Flags().StringVar(&name, "name", "", "Edge System name or ID")
		cmd.AddCommand(c)
	}

	return cmd
}

// ── edge-provisioning governance-template ───────────────────────────────────────

func newEdgeProvisioningGovernanceTemplateCommand(runtime *app.Runtime) *cobra.Command {
	cmd := parentCommand("governance-template", "Manage Governance Templates")

	{ // create
		var edgeSystem, name, xmlFile string
		c := &cobra.Command{
			Use:   "create",
			Short: "Upload a Governance Template",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				if name == "" {
					return argumentError("--name is required")
				}
				if xmlFile == "" {
					return argumentError("--governance-file is required")
				}
				return runtime.Commands.CreateGovernanceTemplate(edgeSystem, name, xmlFile)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		c.Flags().StringVar(&name, "name", "", "Template name")
		c.Flags().StringVar(&xmlFile, "governance-file", "", "Path to DDS Security Governance XML file")
		cmd.AddCommand(c)
	}

	{ // list
		var edgeSystem string
		c := &cobra.Command{
			Use:   "list",
			Short: "List Governance Templates",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				return runtime.Commands.ListGovernanceTemplates(edgeSystem)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		cmd.AddCommand(c)
	}

	{ // delete
		var edgeSystem, templateName string
		c := &cobra.Command{
			Use:   "delete",
			Short: "Delete a Governance Template",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				if templateName == "" {
					return argumentError("--name is required")
				}
				return runtime.Commands.DeleteGovernanceTemplate(edgeSystem, templateName)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		c.Flags().StringVar(&templateName, "name", "", "Template name")
		cmd.AddCommand(c)
	}

	return cmd
}

// ── edge-provisioning permissions-template ──────────────────────────────────────

func newEdgeProvisioningPermissionsTemplateCommand(runtime *app.Runtime) *cobra.Command {
	cmd := parentCommand("permissions-template", "Manage Permissions Templates")

	{ // create
		var edgeSystem, name, xmlFile string
		c := &cobra.Command{
			Use:   "create",
			Short: "Upload a Permissions Template",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				if name == "" {
					return argumentError("--name is required")
				}
				if xmlFile == "" {
					return argumentError("--permissions-file is required")
				}
				return runtime.Commands.CreatePermissionsTemplate(edgeSystem, name, xmlFile)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		c.Flags().StringVar(&name, "name", "", "Template name")
		c.Flags().StringVar(&xmlFile, "permissions-file", "", "Path to DDS Security Permissions XML file")
		cmd.AddCommand(c)
	}

	{ // list
		var edgeSystem string
		c := &cobra.Command{
			Use:   "list",
			Short: "List Permissions Templates",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				return runtime.Commands.ListPermissionsTemplates(edgeSystem)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		cmd.AddCommand(c)
	}

	{ // get
		var edgeSystem, templateName string
		c := &cobra.Command{
			Use:   "get",
			Short: "Get a Permissions Template (includes XML)",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				if templateName == "" {
					return argumentError("--name is required")
				}
				return runtime.Commands.GetPermissionsTemplate(edgeSystem, templateName)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		c.Flags().StringVar(&templateName, "name", "", "Template name")
		cmd.AddCommand(c)
	}

	{ // delete
		var edgeSystem, templateName string
		c := &cobra.Command{
			Use:   "delete",
			Short: "Delete a Permissions Template",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				if templateName == "" {
					return argumentError("--name is required")
				}
				return runtime.Commands.DeletePermissionsTemplate(edgeSystem, templateName)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		c.Flags().StringVar(&templateName, "name", "", "Template name")
		cmd.AddCommand(c)
	}

	return cmd
}

// ── edge-provisioning domain-template ──────────────────────────────────────────

func newEdgeProvisioningDomainTemplateCommand(runtime *app.Runtime) *cobra.Command {
	cmd := parentCommand("domain-template", "Manage Domain Templates")

	{ // create
		var edgeSystem, governanceTemplate, customGovernanceFile, customGovernanceName, domainTag string
		var securityMode string
		var domainID, pskTTLMinutes, deviceCertTTLMinutes int
		c := &cobra.Command{
			Use:   "create",
			Short: "Create a Domain Template",
			Long: `Create a Domain Template

To see available Governance Templates for a service, run:
  rticloud edge-provisioning governance-template list --service <service>`,
			Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				if securityMode != "full" && securityMode != "lightweight" {
					return argumentError("--security-mode must be full or lightweight")
				}
				if securityMode == "lightweight" && (governanceTemplate != "" || customGovernanceFile != "") {
					return argumentError("governance is not allowed with lightweight security")
				}
				if securityMode == "full" && governanceTemplate == "" && customGovernanceFile == "" {
					return argumentError("--governance-template is required (or provide --custom-governance-file to create one inline)")
				}
				if customGovernanceFile != "" && customGovernanceName == "" {
					return argumentError("--custom-governance-name is required when --custom-governance-file is provided")
				}
				return runtime.Commands.CreateDomainTemplate(edgeSystem, domainID, governanceTemplate, domainTag, customGovernanceFile, customGovernanceName, securityMode, pskTTLMinutes, deviceCertTTLMinutes)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		c.Flags().IntVar(&domainID, "domain-id", 0, "DDS domain ID")
		c.Flags().StringVar(&governanceTemplate, "governance-template", "", "Name of an existing Governance Template (see: governance-template list)")
		c.Flags().StringVar(&domainTag, "domain-tag", "", "Tag to identify the domain template")
		c.Flags().StringVar(&securityMode, "security-mode", "full", "Domain security mode: full or lightweight")
		c.Flags().IntVar(&pskTTLMinutes, "psk-ttl-minutes", 0, "PSK lifetime in minutes (server default when omitted)")
		c.Flags().IntVar(&deviceCertTTLMinutes, "device-cert-ttl-minutes", 0, "Provisioning certificate lifetime in minutes (server default when omitted)")
		c.Flags().StringVar(&customGovernanceFile, "custom-governance-file", "", "Path to inline custom Governance XML (creates a Governance Template automatically)")
		c.Flags().StringVar(&customGovernanceName, "custom-governance-name", "", "Name to assign to the Governance Template created from --custom-governance-file")
		cmd.AddCommand(c)
	}

	{ // list
		var edgeSystem string
		c := &cobra.Command{
			Use:   "list",
			Short: "List Domain Templates",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				return runtime.Commands.ListDomainTemplates(edgeSystem)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		cmd.AddCommand(c)
	}

	{ // delete
		var edgeSystem, templateID string
		c := &cobra.Command{
			Use:   "delete",
			Short: "Delete a Domain Template",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				if templateID == "" {
					return argumentError("--template-id is required")
				}
				return runtime.Commands.DeleteDomainTemplate(edgeSystem, templateID)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		c.Flags().StringVar(&templateID, "template-id", "", "Domain Template ID (e.g. 1:rafa)")
		cmd.AddCommand(c)
	}

	return cmd
}

// ── edge-provisioning participant-template ──────────────────────────────────────

func newEdgeProvisioningParticipantTemplateCommand(runtime *app.Runtime) *cobra.Command {
	cmd := parentCommand("participant-template", "Manage Participant Templates")

	{ // create
		var edgeSystem, name, permissionsRef string
		var artifactMaxTTLMinutes int
		c := &cobra.Command{
			Use:   "create",
			Short: "Create a Participant Template",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				if name == "" {
					return argumentError("--name is required")
				}
				if permissionsRef == "" {
					return argumentError("--permissions-ref is required")
				}
				return runtime.Commands.CreateParticipantTemplate(edgeSystem, name, permissionsRef, artifactMaxTTLMinutes)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		c.Flags().StringVar(&name, "name", "", "Participant template name")
		c.Flags().StringVar(&permissionsRef, "permissions-ref", "", "Name of an existing Permissions Template")
		c.Flags().IntVar(&artifactMaxTTLMinutes, "artifact-max-ttl-minutes", 0, "Max artifact TTL in minutes (default: server-side 1440)")
		cmd.AddCommand(c)
	}

	{ // list
		var edgeSystem string
		c := &cobra.Command{
			Use:   "list",
			Short: "List Participant Templates",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				return runtime.Commands.ListParticipantTemplates(edgeSystem)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		cmd.AddCommand(c)
	}

	{ // get
		var edgeSystem, templateName string
		c := &cobra.Command{
			Use:   "get",
			Short: "Show Participant Template details",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				if templateName == "" {
					return argumentError("--name is required")
				}
				return runtime.Commands.GetParticipantTemplate(edgeSystem, templateName)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		c.Flags().StringVar(&templateName, "name", "", "Participant template name")
		cmd.AddCommand(c)
	}

	{ // delete
		var edgeSystem, templateName string
		c := &cobra.Command{
			Use:   "delete",
			Short: "Delete a Participant Template",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				if templateName == "" {
					return argumentError("--name is required")
				}
				return runtime.Commands.DeleteParticipantTemplate(edgeSystem, templateName)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		c.Flags().StringVar(&templateName, "name", "", "Participant template name")
		cmd.AddCommand(c)
	}

	return cmd
}

// ── edge-provisioning campaign ───────────────────────────────────────────────

func validateDomainTemplateParticipant(runtime *app.Runtime, service, domain, participant, flag string) (string, error) {
	mode, err := runtime.Commands.FetchDomainTemplateMode(service, domain)
	if err != nil {
		return "", err
	}
	if mode == "full" && participant == "" {
		return "", argumentError("%s is required for full-security domains", flag)
	}
	if mode == "lightweight" && participant != "" {
		return "", argumentError("%s is not allowed for lightweight-security domains", flag)
	}
	return mode, nil
}

func newEdgeProvisioningCampaignCommand(runtime *app.Runtime) *cobra.Command {
	cmd := parentCommand("campaign", "Manage Campaigns")

	{ // create
		var edgeSystem, participantID, enrollmentList, domainTemplateID string
		c := &cobra.Command{
			Use:   "create",
			Short: "Create a Campaign",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				if enrollmentList == "" {
					return argumentError("--enrollment-list is required")
				}
				if domainTemplateID == "" {
					return argumentError("--domain-tpl-id is required")
				}
				if _, err := validateDomainTemplateParticipant(runtime, edgeSystem, domainTemplateID, participantID, "--participant-tpl-id"); err != nil {
					return err
				}
				return runtime.Commands.CreateCampaign(edgeSystem, participantID, enrollmentList, domainTemplateID)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		c.Flags().StringVar(&participantID, "participant-tpl-id", "", "Participant Template ID (required for full security; omit for lightweight domains)")
		c.Flags().StringVar(&enrollmentList, "enrollment-list", "", "Path to JSON or CSV file with the list of devices to enroll")
		c.Flags().StringVar(&domainTemplateID, "domain-tpl-id", "", "Domain Template ID (see: edge-provisioning domain-template list, field: templateId)")
		cmd.AddCommand(c)
	}

	{ // list
		var edgeSystem string
		c := &cobra.Command{
			Use:   "list",
			Short: "List Campaigns",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				return runtime.Commands.ListCampaigns(edgeSystem)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		cmd.AddCommand(c)
	}

	{ // list-devices
		var edgeSystem, campaignID string
		c := &cobra.Command{
			Use:   "list-devices",
			Short: "List devices in a Campaign",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				if campaignID == "" {
					return argumentError("--campaign-id is required")
				}
				return runtime.Commands.ListCampaignDevices(edgeSystem, campaignID)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		c.Flags().StringVar(&campaignID, "campaign-id", "", "Campaign ID")
		cmd.AddCommand(c)
	}

	{ // delete
		var edgeSystem, campaignID string
		c := &cobra.Command{
			Use:   "delete",
			Short: "Delete a Campaign",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				if campaignID == "" {
					return argumentError("--campaign-id is required")
				}
				return runtime.Commands.DeleteCampaign(edgeSystem, campaignID)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		c.Flags().StringVar(&campaignID, "campaign-id", "", "Campaign ID")
		cmd.AddCommand(c)
	}

	return cmd
}

// ── edge-provisioning participant ────────────────────────────────────────────

func newEdgeProvisioningDeviceCommand(runtime *app.Runtime) *cobra.Command {
	cmd := parentCommand("participant", "Manage Participants")

	{ // list
		var edgeSystem string
		c := &cobra.Command{
			Use:   "list",
			Short: "List all participants in a Provisioning Service",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				return runtime.Commands.ListEdgeDevices(edgeSystem)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		cmd.AddCommand(c)
	}

	{ // revoke
		var edgeSystem, participantID, campaignID, serial string
		c := &cobra.Command{
			Use:   "revoke",
			Short: "Revoke a Participant",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if edgeSystem == "" {
					return argumentError("--service is required")
				}
				if participantID == "" {
					return argumentError("--participant-id is required")
				}
				if campaignID == "" {
					return argumentError("--campaign-id is required")
				}
				if serial == "" {
					return argumentError("--deployment-name is required")
				}
				return runtime.Commands.RevokeDevice(edgeSystem, participantID, campaignID, serial)
			},
		}
		c.Flags().StringVar(&edgeSystem, "service", "", "Provisioning Service name")
		c.Flags().StringVar(&participantID, "participant-id", "", "Participant ID")
		c.Flags().StringVar(&campaignID, "campaign-id", "", "Campaign ID")
		c.Flags().StringVar(&serial, "deployment-name", "", "Identifier of the deployment unit")
		cmd.AddCommand(c)
	}

	return cmd
}

// ── edge-sync ─────────────────────────────────────────────────────────────────

func newEdgeSyncCommand(runtime *app.Runtime) *cobra.Command {
	cmd := parentCommand("edge-sync", "Sync security artifacts from a Provisioning Service to this device")

	// Persistent slot-selection flags shared by all subcommands.
	var connextDir, service, domainID, participantID, serial string
	var debug bool
	cmd.PersistentFlags().StringVar(&connextDir, "connext-dir", "", "Directory for the Connext artifacts tree (default: <workdir>/.connext/agent/<service>/connext_artifacts); does not affect the agent's inbox, log or mTLS files")
	cmd.PersistentFlags().StringVar(&service, "service", "", "Provisioning Service ID (selects the store slot)")
	cmd.PersistentFlags().StringVar(&domainID, "domain-tpl-id", "", "Domain Template ID")
	cmd.PersistentFlags().StringVar(&participantID, "participant-tpl-id", "", "Participant Template ID")
	cmd.PersistentFlags().StringVar(&serial, "deployment-name", "", "Identifier of the deployment unit (node id; selects the store slot); auto-detected from the local serial number for agent enrollment if omitted")
	cmd.PersistentFlags().BoolVar(&debug, "debug", false, "Log HTTP diagnostics to stdout (or to --log-file for the agent subcommand). PSK requests log only the method, /psk, and HTTP status")

	// All edge-sync endpoints use mTLS and require certificate verification.
	cmd.PersistentPreRunE = func(c *cobra.Command, args []string) error {
		// Only explicit CLI destinations select a new base. Store-derived paths
		// keep the project's boundary and must not resolve generated children.
		if flag := c.Flags().Lookup("output"); flag != nil && flag.Changed && flag.Value.String() != "" {
			path := flag.Value.String()
			info, _ := os.Stat(path)
			directory := c.Name() == "renew-cert" || strings.HasSuffix(path, string(filepath.Separator)) || (info != nil && info.IsDir())
			var resolved string
			var err error
			if directory {
				resolved, err = fileoutput.ResolveDirectory(path)
				// Preserve directory intent when the selected directory is new.
				resolved += string(filepath.Separator)
			} else {
				resolved, err = fileoutput.ResolveFile(path)
			}
			if err != nil {
				return err
			}
			if err := flag.Value.Set(resolved); err != nil {
				return err
			}
		}
		// --connext-dir relocates only the Connext artifacts tree; the agent
		// base (inbox, log, mTLS, state) stays under BaseDir.
		if connextDir != "" {
			if err := runtime.ConfigureConnextDir(connextDir); err != nil {
				return err
			}
		}
		if runtime != nil {
			if runtime.EdgeProvision != nil {
				runtime.EdgeProvision.Debug = debug
			}
			if runtime.EdgeSyncAgent != nil {
				runtime.EdgeSyncAgent.Debug = debug
			}
		}
		return nil
	}

	{ // enroll
		var csrFile, keyFile, campaignToken string
		var macs []string
		c := &cobra.Command{
			Use:   "enroll",
			Short: "Enroll this device with a Provisioning Service (first-time setup)",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if serial == "" {
					return argumentError("--deployment-name is required")
				}
				if len(macs) == 0 {
					return argumentError("--mac is required (at least one)")
				}
				if csrFile == "" {
					return argumentError("--csr-file is required")
				}
				// Auto-populate service, participant-id and domain-id from the campaign
				// token when the user has not supplied them explicitly.
				effectiveService := service
				effectiveParticipant := participantID
				if campaignToken != "" {
					if claims := campaignTokenClaims(campaignToken); claims != nil {
						if effectiveService == "" {
							effectiveService = claimString(claims, "edge_system_id")
						}
						if effectiveParticipant == "" {
							effectiveParticipant = claimString(claims, "participant_id")
						}
					}
				}
				if effectiveService == "" {
					return argumentError("--service is required (or provide a --campaign-token that includes the edge_system_id claim)")
				}
				if effectiveParticipant == "" && campaignToken == "" {
					return argumentError("--participant-id is required (or provide a --campaign-token that includes the participant_id claim)")
				}
				domainTemplateID, err := runtime.Commands.EnrollDevice(effectiveService, effectiveParticipant, serial, macs, csrFile, keyFile, campaignToken)
				if err != nil {
					return err
				}
				// Persist the device endpoint URL into the node slot so subsequent
				// commands resolve it from the correct folder. domainTemplateID is
				// guaranteed non-empty here (EnrollDevice errors otherwise).
				if runtime.EdgeStore != nil {
					domain := edgesyncagent.CampaignTokenDeviceDomain(campaignToken)
					if domain == "" {
						return argumentError("campaign token does not contain a device_domain claim; cannot determine device endpoint URL")
					}
					deviceURL := "https://" + domain
					if err := runtime.EdgeStore.WriteNodeURL(effectiveService, domainTemplateID, effectiveParticipant, serial, deviceURL); err != nil {
						_, _ = fmt.Fprintf(runtime.Out, "Warning: could not save device URL: %v\n", err)
					}
				}
				return nil
			},
		}
		c.Flags().StringSliceVar(&macs, "mac", nil, "Device MAC address (can be specified multiple times)")
		c.Flags().StringVar(&csrFile, "csr-file", "", "Path to PEM CSR file")
		c.Flags().StringVar(&keyFile, "key-file", "", "Path to PEM private key file to store alongside the mTLS certificate")
		c.Flags().StringVar(&campaignToken, "campaign-token", "", "Campaign enrollment JWT (required by the enrollment endpoint)")
		cmd.AddCommand(c)
	}

	{ // enroll-direct
		var csrFile, keyFile, domainTemplateIDFlag, participantTemplateIDFlag, deviceName string
		var macs []string
		var genKey bool
		c := &cobra.Command{
			Use:   "enroll-direct",
			Short: "Operator-initiated direct enrollment (no campaign required)",
			Long: `Enroll a device directly using your management token, without a pre-existing campaign.

Unlike 'enroll' (which requires a campaign JWT), this command authenticates
with your regular login credentials and performs enrollment in a single API call.

Supply --participant-template-id for full-security domains; omit it for
lightweight domains.

The --deployment-name flag identifies this deployment on the Provisioning Service.
You may choose any stable, unique string (e.g. device serial number, hostname,
or UUID) — it is stored permanently and cannot be changed after enrollment.

Supply the CSR yourself with --csr-file, or pass --gen-key to have the CLI
generate a fresh private key and CSR locally (the key is kept in the artifact
store, and also written to --key-file when that flag is given).

Requires:
  rticloud login

Example (bring your own CSR):
  rticloud edge-sync enroll-direct \
    --service my-provisioning-service \
    --domain-template-id 1:my-domain \
    --participant-template-id my-participant \
	--deployment-name my-device-001 \
    --csr-file device.csr \
    --key-file device.key

Example (generate the key locally):
  rticloud edge-sync enroll-direct \
    --service my-provisioning-service \
    --domain-template-id 1:my-domain \
    --participant-template-id my-participant \
	--deployment-name my-device-001 \
    --gen-key`,
			Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if service == "" {
					return argumentError("--service is required")
				}
				if domainTemplateIDFlag == "" {
					return argumentError("--domain-template-id is required")
				}
				if serial == "" {
					return argumentError("--deployment-name is required")
				}
				if genKey && csrFile != "" {
					return argumentError("--csr-file and --gen-key are mutually exclusive")
				}
				if !genKey && csrFile == "" {
					return argumentError("either --csr-file or --gen-key is required")
				}
				if _, err := validateDomainTemplateParticipant(runtime, service, domainTemplateIDFlag, participantTemplateIDFlag, "--participant-template-id"); err != nil {
					return err
				}
				_, _, err := runtime.Commands.EnrollDeviceDirect(service, domainTemplateIDFlag, participantTemplateIDFlag, serial, macs, deviceName, csrFile, keyFile, genKey)
				return err
			},
		}
		c.Flags().StringVar(&csrFile, "csr-file", "", "Path to PEM CSR file (mutually exclusive with --gen-key)")
		c.Flags().BoolVar(&genKey, "gen-key", false, "Generate the private key and CSR locally instead of supplying --csr-file")
		c.Flags().StringVar(&keyFile, "key-file", "", "Path to PEM private key file to store alongside the mTLS certificate (with --gen-key, the generated key is also written here)")
		c.Flags().StringVar(&domainTemplateIDFlag, "domain-template-id", "", "Domain Template ID (see: edge-provisioning domain-template list, field: templateId)")
		c.Flags().StringVar(&participantTemplateIDFlag, "participant-template-id", "", "Participant Template ID (required for full security; omit for lightweight domains)")
		c.Flags().StringSliceVar(&macs, "mac", nil, "Device MAC address (optional, can be specified multiple times)")
		c.Flags().StringVar(&deviceName, "device-name", "", "Device name to record in the inventory (optional)")
		cmd.AddCommand(c)
	}

	{ // identity
		var url, certFile, keyFile, caFile, serverAddr, csrFile, output string
		c := &cobra.Command{
			Use:   "identity",
			Short: "Request or renew an identity certificate",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if participantID == "" {
					return argumentError("--participant-id is required")
				}
				cert, key, ca := certFile, keyFile, caFile
				if runtime != nil && runtime.EdgeStore != nil {
					cert, key, ca = runtime.EdgeStore.ResolveNodeMTLS(service, domainID, participantID, serial, cert, key, ca)
				}
				out := resolveNodeOutput(runtime, service, domainID, participantID, serial, output)
				resolvedURL, err := resolveConnextURL(runtime, serial, service, domainID, participantID, url)
				if err != nil {
					return err
				}
				return runtime.EdgeProvision.RequestIdentity(resolvedURL, cert, key, ca, serverAddr, csrFile, out)
			},
		}
		c.Flags().StringVar(&url, "url", "", "Device endpoint URL (auto-resolved from store "+slotResolutionNote+")")
		c.Flags().StringVar(&certFile, "cert", "", "Path to client certificate PEM file")
		c.Flags().StringVar(&keyFile, "key", "", "Path to client private key PEM file")
		c.Flags().StringVar(&caFile, "ca", "", "Path to Provisioning Service CA chain PEM file")
		c.Flags().StringVar(&serverAddr, "server", "", "TCP address to connect to (e.g. nlb.example.com:443); overrides DNS lookup while preserving TLS SNI")
		c.Flags().StringVar(&csrFile, "csr-file", "", "Path to PEM CSR file (required for first issuance)")
		c.Flags().StringVarP(&output, "output", "o", "", "Save identityCertPem to this path (defaults to the node's Connext artifacts dir "+slotResolutionNote+")")
		cmd.AddCommand(c)
	}

	{ // permissions
		var url, certFile, keyFile, caFile, serverAddr, output string
		c := &cobra.Command{
			Use:   "permissions",
			Short: "Request or renew a permissions document",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if participantID == "" {
					return argumentError("--participant-id is required")
				}
				cert, key, ca := certFile, keyFile, caFile
				if runtime != nil && runtime.EdgeStore != nil {
					cert, key, ca = runtime.EdgeStore.ResolveNodeMTLS(service, domainID, participantID, serial, cert, key, ca)
				}
				out := resolveNodeOutput(runtime, service, domainID, participantID, serial, output)
				resolvedURL, err := resolveConnextURL(runtime, serial, service, domainID, participantID, url)
				if err != nil {
					return err
				}
				return runtime.EdgeProvision.RequestPermissions(resolvedURL, cert, key, ca, serverAddr, out)
			},
		}
		c.Flags().StringVar(&url, "url", "", "Device endpoint URL (auto-resolved from store "+slotResolutionNote+")")
		c.Flags().StringVar(&certFile, "cert", "", "Path to client certificate PEM file")
		c.Flags().StringVar(&keyFile, "key", "", "Path to client private key PEM file")
		c.Flags().StringVar(&caFile, "ca", "", "Path to Provisioning Service CA chain PEM file")
		c.Flags().StringVar(&serverAddr, "server", "", "TCP address to connect to (e.g. nlb.example.com:443); overrides DNS lookup while preserving TLS SNI")
		c.Flags().StringVarP(&output, "output", "o", "", "Save permissionsDocSmime to this path (defaults to the node's Connext artifacts dir "+slotResolutionNote+")")
		cmd.AddCommand(c)
	}

	{ // psk
		var url, certFile, keyFile, caFile, serverAddr, output string
		c := &cobra.Command{
			Use:   "psk",
			Short: "Request or rotate a Pre-Shared Key",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				cert, key, ca := certFile, keyFile, caFile
				if runtime != nil && runtime.EdgeStore != nil {
					cert, key, ca = runtime.EdgeStore.ResolveNodeMTLS(service, domainID, participantID, serial, cert, key, ca)
				}
				out := resolveDomainOutput(runtime, service, domainID, output)
				resolvedURL, err := resolveConnextURL(runtime, serial, service, domainID, participantID, url)
				if err != nil {
					return err
				}
				return runtime.EdgeProvision.RequestPSK(resolvedURL, cert, key, ca, serverAddr, out)
			},
		}
		c.Flags().StringVar(&url, "url", "", "Device endpoint URL (auto-resolved from store "+slotResolutionNote+")")
		c.Flags().StringVar(&certFile, "cert", "", "Path to client certificate PEM file")
		c.Flags().StringVar(&keyFile, "key", "", "Path to client private key PEM file")
		c.Flags().StringVar(&caFile, "ca", "", "Path to Provisioning Service CA chain PEM file")
		c.Flags().StringVar(&serverAddr, "server", "", "TCP address to connect to (e.g. nlb.example.com:443); overrides DNS lookup while preserving TLS SNI")
		c.Flags().StringVarP(&output, "output", "o", "", "Save PSK JSON to this path (defaults to the domain's Connext artifacts dir when --service and --domain-tpl-id are set)")
		cmd.AddCommand(c)
	}

	{ // crl
		var url, certFile, keyFile, caFile, serverAddr, output string
		c := &cobra.Command{
			Use:   "crl",
			Short: "Fetch the Certificate Revocation List",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if participantID == "" {
					return argumentError("--participant-id is required")
				}
				cert, key, ca := certFile, keyFile, caFile
				if runtime != nil && runtime.EdgeStore != nil {
					cert, key, ca = runtime.EdgeStore.ResolveNodeMTLS(service, domainID, participantID, serial, cert, key, ca)
				}
				out := resolveDomainOutput(runtime, service, domainID, output)
				resolvedURL, err := resolveConnextURL(runtime, serial, service, domainID, participantID, url)
				if err != nil {
					return err
				}
				return runtime.EdgeProvision.GetCRL(resolvedURL, cert, key, ca, serverAddr, out)
			},
		}
		c.Flags().StringVar(&url, "url", "", "Device endpoint URL (auto-resolved from store "+slotResolutionNote+")")
		c.Flags().StringVar(&certFile, "cert", "", "Path to client certificate PEM file")
		c.Flags().StringVar(&keyFile, "key", "", "Path to client private key PEM file")
		c.Flags().StringVar(&caFile, "ca", "", "Path to Provisioning Service CA chain PEM file")
		c.Flags().StringVar(&serverAddr, "server", "", "TCP address to connect to (e.g. nlb.example.com:443); overrides DNS lookup while preserving TLS SNI")
		c.Flags().StringVarP(&output, "output", "o", "", "Output path (defaults to the domain's Connext artifacts dir when --service and --domain-tpl-id are set)")
		cmd.AddCommand(c)
	}

	{ // renew-cert
		var url, certFile, keyFile, caFile, serverAddr, csrFile, output string
		var validityMinutes int
		c := &cobra.Command{
			Use:   "renew-cert",
			Short: "Renew the mTLS device certificate using the same key pair",
			Long: `Renew the mTLS device certificate without rotating the private key.

The device presents its current certificate via mTLS.  The server verifies that
the CSR subject and public key match the current certificate before signing and
returning a fresh certificate valid for a new period.

Provide a CSR generated from the same private key currently in use
(the node's mtls_artifacts/node.key).  When the slot is fully identified the
renewed certificate and CA chain are saved directly into the node's
mtls_artifacts/ directory.`,
			Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if csrFile == "" {
					return argumentError("--csr-file is required")
				}
				cert, key, ca := certFile, keyFile, caFile
				if runtime != nil && runtime.EdgeStore != nil {
					cert, key, ca = runtime.EdgeStore.ResolveNodeMTLS(service, domainID, participantID, serial, cert, key, ca)
				}
				resolvedURL, err := resolveConnextURL(runtime, serial, service, domainID, participantID, url)
				if err != nil {
					return err
				}
				out := resolveMTLSOutput(runtime, service, domainID, participantID, serial, output)
				return runtime.EdgeProvision.RenewDeviceCert(resolvedURL, cert, key, ca, serverAddr, csrFile, validityMinutes, out)
			},
		}
		c.Flags().StringVar(&url, "url", "", "Device endpoint URL (auto-resolved from store "+slotResolutionNote+")")
		c.Flags().StringVar(&certFile, "cert", "", "Path to client certificate PEM file")
		c.Flags().StringVar(&keyFile, "key", "", "Path to client private key PEM file")
		c.Flags().StringVar(&caFile, "ca", "", "Path to Provisioning Service CA chain PEM file")
		c.Flags().StringVar(&serverAddr, "server", "", "TCP address to connect to (e.g. nlb.example.com:443); overrides DNS lookup while preserving TLS SNI")
		c.Flags().StringVar(&csrFile, "csr-file", "", "Path to PEM CSR file (must be signed by the same key as the current device certificate)")
		c.Flags().IntVar(&validityMinutes, "validity-minutes", 0, "Requested certificate lifetime in minutes (0 = server default)")
		c.Flags().StringVarP(&output, "output", "o", "", "Directory to save node.crt and ca-chain.crt (defaults to the node's mtls_artifacts dir "+slotResolutionNote+")")
		cmd.AddCommand(c)
	}

	{ // status
		var url, certFile, keyFile, caFile, serverAddr string
		c := &cobra.Command{
			Use:   "status",
			Short: "Get this device's enrollment and artifact status",
			Args:  cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				cert, key, ca := certFile, keyFile, caFile
				if runtime != nil && runtime.EdgeStore != nil {
					cert, key, ca = runtime.EdgeStore.ResolveNodeMTLS(service, domainID, participantID, serial, cert, key, ca)
				}
				resolvedURL, err := resolveConnextURL(runtime, serial, service, domainID, participantID, url)
				if err != nil {
					return err
				}
				return runtime.EdgeProvision.DeviceStatus(resolvedURL, cert, key, ca, serverAddr)
			},
		}
		c.Flags().StringVar(&url, "url", "", "Device endpoint URL (auto-resolved from store "+slotResolutionNote+")")
		c.Flags().StringVar(&certFile, "cert", "", "Path to client certificate PEM file")
		c.Flags().StringVar(&keyFile, "key", "", "Path to client private key PEM file")
		c.Flags().StringVar(&caFile, "ca", "", "Path to Provisioning Service CA chain PEM file")
		c.Flags().StringVar(&serverAddr, "server", "", "TCP address to connect to (e.g. nlb.example.com:443); overrides DNS lookup while preserving TLS SNI")
		cmd.AddCommand(c)
	}

	{ // agent
		var crlInterval time.Duration
		var logFile string
		var manualMode bool
		var agentMACs []string
		var campaignToken string
		c := &cobra.Command{
			Use:   "agent",
			Short: "Run the artifact lifecycle agent (foreground process)",
			Long: `Run the long-lived artifact lifecycle agent.

The agent autonomously manages enrollment, identity certificates, permissions,
PSK, and CRL for one or more Participant Profiles.

On first run an interactive wizard enrolls the device, either directly with
your Connext Cloud account (pick the Provisioning Service, Domain Template and
Participant Template from lists; requires 'rticloud login') or with a campaign
token issued by an operator. The deployment name defaults to the local serial
number; use --deployment-name to override it. MAC addresses are auto-detected;
use --manual to confirm or override these values.

For unattended provisioning skip the wizard entirely by passing either
--campaign-token, or --service and --domain-tpl-id (plus
--participant-tpl-id for full-security domains) for direct enrollment with
your management login.

Once the agent is running, additional profiles can be enrolled with the
'enroll' sub-command or by dropping an enroll-*.json file into the inbox
directory.

The process runs in the foreground. Use systemd (Type=simple), launchd, or
your container runtime for supervision.`,
			Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, args []string) error {
				if crlInterval > 0 {
					runtime.EdgeSyncAgent.CRLInterval = crlInterval
				}
				if !cmd.Flags().Changed("log-file") && runtime.EdgeStore != nil {
					logFile = runtime.EdgeStore.LogPath()
				} else if logFile != "" {
					resolved, err := fileoutput.ResolveFile(logFile)
					if err != nil {
						return err
					}
					logFile = resolved
				}
				runtime.EdgeSyncAgent.LogFile = logFile
				runtime.EdgeSyncAgent.ManualMode = manualMode
				runtime.EdgeSyncAgent.DeploymentName = serial
				runtime.EdgeSyncAgent.MACs = agentMACs
				runtime.EdgeSyncAgent.CampaignToken = campaignToken
				runtime.EdgeSyncAgent.Service = service
				runtime.EdgeSyncAgent.DomainTemplateID = domainID
				runtime.EdgeSyncAgent.ParticipantTemplateID = participantID
				err := runtime.EdgeSyncAgent.Run(cmd.Context())
				if err == nil {
					return nil
				}
				if _, ok := err.(common.UserError); ok {
					return gateway.GatewayError{Message: "Agent enrollment cancelled."}
				}
				if err == context.Canceled || err == context.DeadlineExceeded {
					return gateway.GatewayError{Message: "Agent enrollment cancelled."}
				}
				return err
			},
		}
		c.Flags().DurationVar(&crlInterval, "crl-interval", 5*time.Minute, "How often to refresh the Certificate Revocation List")
		c.Flags().StringVar(&logFile, "log-file", ".connext/agent/rticloud-edge-agent.log", "Path to the agent log file (empty to disable)")
		c.Flags().BoolVar(&manualMode, "manual", false, "Prompt to confirm or override the deployment name and MAC addresses during first-run enrollment")
		c.Flags().StringSliceVar(&agentMACs, "macs", nil, "Comma-separated MAC addresses to use instead of auto-detecting")
		c.Flags().StringVar(&campaignToken, "campaign-token", "", "Campaign enrollment JWT for headless first-run enrollment (skips the wizard)")

		{ // agent enroll
			var campaignToken, deviceName string
			var macs []string
			enroll := &cobra.Command{
				Use:   "enroll",
				Short: "Enroll an additional Participant Profile into the running agent",
				Long: `Write an enrollment request to the agent inbox.

The agent picks up the request within its poll interval (default 10 s) and
runs the full enrollment flow autonomously.

With --campaign-token, the token is decoded to extract the service ID and
participant ID automatically.  Without it, pass --service, --domain-tpl-id and
--participant-tpl-id for a full-security domain, or omit --participant-tpl-id
for a lightweight domain. Direct enrollment uses the agent's management login.`,
				Args: cobra.NoArgs,
				RunE: func(cmd *cobra.Command, args []string) error {
					var securityMode string
					if campaignToken == "" {
						if service == "" || domainID == "" {
							return argumentError("provide --campaign-token, or --service and --domain-tpl-id for direct enrollment")
						}
						var err error
						securityMode, err = validateDomainTemplateParticipant(runtime, service, domainID, participantID, "--participant-tpl-id")
						if err != nil {
							return err
						}
					}
					inboxDir := runtime.EdgeSyncAgent.InboxDir
					if serial == "" {
						serial = edgesyncagent.DetectSerial()
					}
					if len(macs) == 0 {
						macs = edgesyncagent.DetectMACs()
					}
					var req edgesyncagent.EnrollRequest
					if campaignToken != "" {
						if deviceName == "" {
							return argumentError("--device-name is required (the name registered in the inventory)")
						}
						serviceID, tokenParticipantID, err := edgesyncagent.ParseCampaignToken(campaignToken)
						if err != nil {
							return &clierror.Error{Code: clierror.CodeInvalidArgument, Message: fmt.Sprintf("invalid campaign token: %v", err), Cause: err}
						}
						req = edgesyncagent.EnrollRequest{
							ServiceID:     serviceID,
							ParticipantID: tokenParticipantID,
							CampaignToken: campaignToken,
							Serial:        serial,
							MACs:          macs,
							DeviceName:    deviceName,
						}
					} else {
						req = edgesyncagent.EnrollRequest{
							ServiceID:        service,
							DomainTemplateID: domainID,
							ParticipantID:    participantID,
							SecurityMode:     securityMode,
							Serial:           serial,
							MACs:             macs,
							DeviceName:       deviceName,
						}
					}
					data, _ := json.MarshalIndent(req, "", "  ")
					fname := strings.ReplaceAll(req.ServiceID+"-"+req.ParticipantID, "/", "_") + ".json"
					dest := filepath.Join(inboxDir, "enroll-"+fname)
					if err := fileoutput.ValidateWithin(inboxDir, dest, fileoutput.File); err != nil {
						return err
					}
					if err := fileoutput.MkdirAll(inboxDir, 0o755); err != nil {
						return err
					}
					if err := fileoutput.WriteFile(dest, append(data, '\n'), 0o600); err != nil {
						return err
					}
					_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Enrollment request written to %s\n", dest)
					_, _ = fmt.Fprintln(cmd.OutOrStdout(), "The agent will process it within its next poll interval.")
					return nil
				},
			}
			enroll.Flags().StringVar(&campaignToken, "campaign-token", "", "Campaign enrollment JWT (omit for direct enrollment; --participant-tpl-id is required only for full security)")
			enroll.Flags().StringVar(&deviceName, "device-name", "", "Device name as registered in the inventory (used as CSR Common Name prefix)")
			enroll.Flags().StringArrayVar(&macs, "mac", nil, "MAC address (auto-detected if omitted; repeatable)")
			c.AddCommand(enroll)
		}

		{ // agent reset
			reset := &cobra.Command{
				Use:   "reset",
				Short: "Remove all agent state and start fresh",
				Long: `Remove all enrolled profiles, certificates, keys, and cached artifacts from
.connext/agent. The agent log and the parent .connext directory are left in
place. The next run of the agent will trigger the first-run enrollment wizard.`,
				Args: cobra.NoArgs,
				RunE: func(cmd *cobra.Command, args []string) error {
					return runtime.EdgeSyncAgent.Reset()
				},
			}
			c.AddCommand(reset)
		}

		cmd.AddCommand(c)
	}

	return cmd
}
