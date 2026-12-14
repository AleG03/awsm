package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"awsm/internal/aws"
	"awsm/internal/tui"

	"github.com/spf13/cobra"
)

var (
	runProfile    string
	runProfiles   []string
	runSSOSession string
	runRole       string
	runRegions    []string
	runYes        bool
	runParallel   int
)

var runCmd = &cobra.Command{
	Use:   "run [selection flags] -- <command> [args...]",
	Short: "Run a command or script with AWS credentials, on one or many profiles and regions",
	Long: `Resolve AWS credentials and execute the given command with AWS_* environment
variables set. The parent shell environment is NOT modified.

Profile selection (pick one; default is the active profile):
  --profile        a single profile
  --profiles       an explicit comma-separated list
  --sso-session    every profile of an SSO session
--role narrows the selection to profiles with that SSO role name.

Regions: --region takes one or more regions (comma-separated or repeated); the
command runs once per profile per region. Without it, each profile's own
region is used.

When more than one run is selected, the list is shown and confirmed first
(skip with --yes), a failing run does not stop the others, and the exit code
is non-zero if any run failed. Runs are sequential unless --parallel N is
given: then credentials are resolved first, one profile at a time, and up to N
runs go at once, each one's output printed as a block when it ends. Commands
run in parallel get no stdin.

Use a literal -- separator to delimit awsm flags from the command to execute.

Examples:
  awsm run -- aws s3 ls
  awsm run --profile prod -- terraform plan
  awsm run --sso-session acme --role ReadOnly -- aws sts get-caller-identity
  awsm run --profiles dev,prod -r eu-west-1,us-east-1 -- ./audit.sh
  awsm run --sso-session acme -y -P 8 -- aws s3 ls
  awsm run --sso-session acme -y -- sh -c 'aws ec2 describe-vpcs | jq .'`,
	Args: cobra.MinimumNArgs(1),
	RunE: runRun,
}

func init() {
	runCmd.Flags().StringVarP(&runProfile, "profile", "p", "", "Profile to use (defaults to active profile)")
	runCmd.Flags().StringSliceVar(&runProfiles, "profiles", nil, "Comma-separated list of profiles to run on")
	runCmd.Flags().StringVar(&runSSOSession, "sso-session", "", "Run on every profile of this SSO session")
	runCmd.Flags().StringVar(&runRole, "role", "", "Only profiles with this SSO role name (case-insensitive)")
	runCmd.Flags().StringSliceVarP(&runRegions, "region", "r", nil, "Region(s) to run in (defaults to each profile's region)")
	runCmd.Flags().BoolVarP(&runYes, "yes", "y", false, "Skip the confirmation when running on more than one target")
	runCmd.Flags().IntVarP(&runParallel, "parallel", "P", 1, "Run up to N targets at once (output is shown per run when it ends; no stdin)")
	runCmd.MarkFlagsMutuallyExclusive("profile", "profiles", "sso-session")
	runCmd.RegisterFlagCompletionFunc("profile", aws.CompleteProfiles)
	runCmd.RegisterFlagCompletionFunc("profiles", aws.CompleteProfiles)
	rootCmd.AddCommand(runCmd)
}

type runTarget struct {
	profile, region string
}

// selectRunProfiles picks the profiles to run on. Pure, so it can be tested
// without an AWS config.
func selectRunProfiles(all []aws.ProfileInfo, single string, list []string, ssoSession, role string) ([]aws.ProfileInfo, error) {
	byName := make(map[string]aws.ProfileInfo, len(all))
	for _, p := range all {
		byName[p.Name] = p
	}

	var picked []aws.ProfileInfo
	switch {
	case ssoSession != "":
		for _, p := range all {
			if p.Type == aws.ProfileTypeSSO && p.SSOSession == ssoSession {
				picked = append(picked, p)
			}
		}
		if len(picked) == 0 {
			return nil, fmt.Errorf("no profiles found for SSO session '%s'", ssoSession)
		}
	default:
		names := list
		if len(names) == 0 {
			names = []string{single}
		}
		for _, n := range names {
			p, ok := byName[n]
			if !ok {
				return nil, fmt.Errorf("profile '%s' not found", n)
			}
			picked = append(picked, p)
		}
	}

	if role == "" {
		return picked, nil
	}
	var filtered []aws.ProfileInfo
	for _, p := range picked {
		if strings.EqualFold(p.SSORoleName, role) {
			filtered = append(filtered, p)
		}
	}
	if len(filtered) == 0 {
		return nil, fmt.Errorf("no selected profile has role '%s'", role)
	}
	return filtered, nil
}

// expandRunTargets crosses profiles with regions; with no regions each profile
// keeps its own (possibly empty) region.
func expandRunTargets(profiles []aws.ProfileInfo, regions []string) []runTarget {
	var out []runTarget
	for _, p := range profiles {
		regs := regions
		if len(regs) == 0 {
			regs = []string{p.Region}
		}
		for _, r := range regs {
			out = append(out, runTarget{p.Name, r})
		}
	}
	return out
}

func runRun(cmd *cobra.Command, args []string) error {
	if runParallel < 1 {
		return fmt.Errorf("--parallel must be at least 1")
	}
	for _, r := range runRegions {
		if !aws.IsValidRegion(r) {
			return fmt.Errorf("invalid region: %s", r)
		}
	}

	single := ""
	if len(runProfiles) == 0 && runSSOSession == "" {
		name, err := resolveProfileName(runProfile)
		if err != nil {
			if errors.Is(err, aws.ErrNoActiveProfile) {
				return fmt.Errorf("no active profile; pass --profile, --profiles or --sso-session, or run `awsm profile set <name>` first")
			}
			return err
		}
		single = name
	}

	all, err := aws.ListProfilesDetailed()
	if err != nil {
		return err
	}
	profiles, err := selectRunProfiles(all, single, runProfiles, runSSOSession, runRole)
	if err != nil {
		return err
	}
	targets := expandRunTargets(profiles, runRegions)

	bin, err := exec.LookPath(args[0])
	if err != nil {
		return fmt.Errorf("command not found: %s", args[0])
	}

	multi := len(targets) > 1
	if multi && !runYes {
		tui.PrintHeader(fmt.Sprintf("%s will run on %d targets", strings.Join(args, " "), len(targets)))
		for _, t := range targets {
			tui.PrintBullet(targetLabel(t))
		}
		ok, err := tui.Confirm("Proceed?")
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("aborted")
		}
	}

	ssoOf := map[string]string{}
	for _, p := range profiles {
		ssoOf[p.Name] = p.SSOSession
	}
	deadSSO := map[string]error{}
	credsByProfile := map[string]*aws.TempCredentials{}
	credErrs := map[string]error{}
	// credsFor resolves a profile once, logging in or prompting for MFA if
	// needed. Not safe for concurrent use: logins and prompts stay sequential.
	credsFor := func(profile string) (*aws.TempCredentials, error) {
		if creds, ok := credsByProfile[profile]; ok {
			return creds, nil
		}
		if err := credErrs[profile]; err != nil {
			return nil, err
		}
		if err := deadSSO[ssoOf[profile]]; err != nil {
			credErrs[profile] = err
			return nil, err
		}
		// 2 min budget per profile for MFA/SSO login, as the single run always had.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		creds, _, err := ensureCredentialsWithLogin(ctx, profile)
		cancel()
		if err != nil {
			credErrs[profile] = err
			// Still no valid token after the helper's login attempt: the login
			// itself failed, so don't retry it for every other profile of the
			// same session.
			if s := ssoOf[profile]; s != "" {
				if exp, ok := aws.SSOTokenExpiry(profile); !ok || time.Now().After(exp) {
					deadSSO[s] = fmt.Errorf("SSO session '%s' unavailable: %w", s, err)
				}
			}
			return nil, err
		}
		credsByProfile[profile] = creds
		return creds, nil
	}

	var failed []string
	credFailed := func(t runTarget, err error) {
		tui.PrintError(fmt.Sprintf("%s: %v", targetLabel(t), err))
		failed = append(failed, targetLabel(t))
	}

	if multi && runParallel > 1 {
		// Credentials first, one profile at a time, so logins and MFA prompts
		// never overlap; then the runs, at most runParallel at once.
		var ready []runTarget
		for _, t := range targets {
			if _, err := credsFor(t.profile); err != nil {
				credFailed(t, err)
				continue
			}
			ready = append(ready, t)
		}
		failed = append(failed, runParallelTargets(bin, args, ready, credsByProfile, runParallel)...)
	} else {
		for _, t := range targets {
			creds, err := credsFor(t.profile)
			if err != nil {
				if !multi {
					return err
				}
				credFailed(t, err)
				continue
			}

			if multi {
				fmt.Fprintf(os.Stderr, "\n%s\n", tui.FormatBold("▶ "+targetLabel(t)))
			}
			code, interrupted, err := runChild(bin, args, aws.BuildEnvForProfile(creds, t.region, t.profile))
			if err != nil {
				return err
			}
			if !multi {
				if code != 0 {
					os.Exit(code)
				}
				return nil
			}
			if code != 0 {
				failed = append(failed, fmt.Sprintf("%s (exit %d)", targetLabel(t), code))
			}
			if interrupted {
				return fmt.Errorf("interrupted at %s", targetLabel(t))
			}
		}
	}

	fmt.Fprintln(os.Stderr)
	if len(failed) == 0 {
		tui.PrintSuccess(fmt.Sprintf("All %d runs succeeded", len(targets)))
		return nil
	}
	for _, f := range failed {
		tui.PrintBullet(f)
	}
	return fmt.Errorf("%d of %d runs failed", len(failed), len(targets))
}

// runParallelTargets runs up to n targets at once. Each run's stdout and stderr
// are collected and printed as one block when it ends, so outputs never
// interleave; stdin is not available to the commands. A signal stops new runs,
// is passed on to the running ones, and still prints what they produced.
func runParallelTargets(bin string, args []string, targets []runTarget, creds map[string]*aws.TempCredentials, n int) []string {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer stop()

	var (
		wg     sync.WaitGroup
		mu     sync.Mutex
		failed []string
	)
	sem := make(chan struct{}, n)
	for i, t := range targets {
		select {
		case <-ctx.Done():
		case sem <- struct{}{}:
		}
		if ctx.Err() != nil {
			mu.Lock()
			for _, rest := range targets[i:] {
				failed = append(failed, targetLabel(rest)+" (not started)")
			}
			mu.Unlock()
			break
		}
		wg.Go(func() {
			defer func() { <-sem }()
			c := exec.CommandContext(ctx, bin, args[1:]...)
			c.Cancel = func() error { return c.Process.Signal(os.Interrupt) }
			c.Env = aws.BuildEnvForProfile(creds[t.profile], t.region, t.profile)
			var out bytes.Buffer
			c.Stdout, c.Stderr = &out, &out
			err := c.Run()

			mu.Lock()
			defer mu.Unlock()
			fmt.Fprintf(os.Stderr, "\n%s\n", tui.FormatBold("▶ "+targetLabel(t)))
			os.Stdout.Write(out.Bytes())
			var exitErr *exec.ExitError
			switch {
			case ctx.Err() != nil && err != nil:
				failed = append(failed, targetLabel(t)+" (interrupted)")
			case errors.As(err, &exitErr):
				failed = append(failed, fmt.Sprintf("%s (exit %d)", targetLabel(t), exitErr.ExitCode()))
			case err != nil:
				failed = append(failed, fmt.Sprintf("%s (%v)", targetLabel(t), err))
			}
		})
	}
	wg.Wait()
	return failed
}

func targetLabel(t runTarget) string {
	if t.region == "" {
		return t.profile
	}
	return t.profile + " · " + t.region
}

// runChild executes the command, forwarding termination signals to it, and
// returns its exit code and whether a signal arrived while it ran.
func runChild(bin string, args, env []string) (int, bool, error) {
	child := exec.Command(bin, args[1:]...)
	child.Env = env
	child.Stdin = os.Stdin
	child.Stdout = os.Stdout
	child.Stderr = os.Stderr

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer signal.Stop(sigCh)

	if err := child.Start(); err != nil {
		return 0, false, fmt.Errorf("failed to start %s: %w", args[0], err)
	}

	interrupted := make(chan bool, 1)
	done := make(chan struct{})
	go func() {
		got := false
		for {
			select {
			case sig := <-sigCh:
				got = true
				_ = child.Process.Signal(sig)
			case <-done:
				interrupted <- got
				return
			}
		}
	}()

	err := child.Wait()
	close(done)
	got := <-interrupted

	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), got, nil
		}
		return 0, got, err
	}
	return 0, got, nil
}
