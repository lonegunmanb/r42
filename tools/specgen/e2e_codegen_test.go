package specgen

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lonegunmanb/sofa/nib/tlcrunner"
)

func TestStage0_OfflineRefTicketGoWorkPreservesPathsWithSpaces(t *testing.T) {
	t.Parallel()

	repoRoot := filepath.Join(t.TempDir(), "Go Projects", "r42")
	workFile := filepath.Join(t.TempDir(), "go.work")
	require.NoError(t, os.WriteFile(workFile, []byte(offlineRefTicketGoWork(repoRoot)), 0o600))

	cmd := exec.CommandContext(t.Context(), "go", "work", "edit", "-json", workFile)
	output, err := cmd.CombinedOutput()
	require.NoError(t, err, "go work edit -json failed:\n%s", output)

	var parsed struct {
		Use []struct {
			DiskPath string `json:"DiskPath"`
		} `json:"Use"`
	}
	require.NoError(t, json.Unmarshal(output, &parsed), "go work edit -json output:\n%s", output)
	require.Len(t, parsed.Use, 2)
	assert.Equal(t, []string{filepath.ToSlash(repoRoot), "."}, []string{parsed.Use[0].DiskPath, parsed.Use[1].DiskPath})
}

func TestStage0_MemHarnessTranscriptRequiresNamedTestPass(t *testing.T) {
	t.Parallel()

	packageOnly := strings.Join([]string{
		`{"Action":"start","Package":"example.com/reftickettest"}`,
		`{"Action":"output","Package":"example.com/reftickettest","Output":"ok  \texample.com/reftickettest\t0.001s\n"}`,
		`{"Action":"pass","Package":"example.com/reftickettest"}`,
	}, "\n")
	err := validateMemHarnessTranscript([]byte(packageOnly))
	require.Error(t, err)
	require.ErrorContains(t, err, refTicketMemHarnessTestName)

	namedPass := strings.Join([]string{
		`{"Action":"start","Package":"example.com/reftickettest"}`,
		`{"Action":"pass","Package":"example.com/reftickettest","Test":"` + refTicketMemHarnessTestName + `"}`,
		`{"Action":"pass","Package":"example.com/reftickettest"}`,
	}, "\n")
	require.NoError(t, validateMemHarnessTranscript([]byte(namedPass)))
}

const (
	refTicketSpecRelative       = "tools/specgen/testdata/refticket/ticket_spec.go"
	refTicketMemHarnessTestName = "TestRefTicketMemHarnessFlow"
)

const refTicketOnClaim = `func OnClaim(s *actorspec.Ctx, ctrl *TicketCtrl, dom TicketDomain, req ClaimRequest) ClaimResponse {
	s.Require(ctrl.Status == "IDLE")
	ctrl.Status = "CLAIMED"
	ctrl.Epoch = ctrl.Epoch + 1
	s.ScheduleReminder("ticket-complete", time.Minute, 0)
	return ClaimResponse{Claimed: true}
}
`

func TestStage0_RefTicketDualCodegen(t *testing.T) {
	t.Parallel()

	root := repoRoot(t)
	spec := filepath.Join(root, filepath.FromSlash(refTicketSpecRelative))

	code, stdout, stderr := runSpecgen(t, Options{RepoRoot: root}, "--spec", spec, "--check")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "Ticket")

	goDir := filepath.Join(t.TempDir(), "go")
	tlaDir := filepath.Join(t.TempDir(), "tla")
	code, _, stderr = runSpecgen(t, Options{RepoRoot: root},
		"--spec", spec, "--go-out", goDir, "--tla-out", tlaDir)
	require.Equal(t, 0, code, stderr)

	goFiles := snapshotDir(t, goDir)
	require.Contains(t, goFiles, "domain_iface.gen.go")
	require.Contains(t, goFiles, "ticket_actor.gen.go")
	require.Len(t, goFiles, 2)

	tlaFiles := snapshotDir(t, tlaDir)
	require.Contains(t, tlaFiles, "Ticket.tla")
	require.Contains(t, tlaFiles, "Ticket.cfg")
	require.Len(t, tlaFiles, 2)

	for name, raw := range goFiles {
		formatted, err := format.Source(raw)
		require.NoError(t, err, name)
		assert.Equal(t, string(raw), string(formatted), "%s must be go/format clean", name)
		assertGeneratedImportsAllowed(t, name, raw)
	}

	tlaText := string(tlaFiles["Ticket.tla"])
	cfgText := string(tlaFiles["Ticket.cfg"])
	assert.Contains(t, tlaText, "WF_vars(Complete)")
	assert.Contains(t, cfgText, "Inv_DoneHasPositiveEpoch")
	assert.Contains(t, cfgText, "Live_ClaimedEventuallyDone")
}

func TestStage0Codegen_Adversarial(t *testing.T) {
	// Probe 1: Probe1_ConcurrentRunsAreDeterministic checks parallel output determinism.
	// Probe 2: Probe2_CRLFFingerprintMatchesLF checks newline-normalized fingerprints.
	// Probe 3: Probe3_GeneratedASTImportsStayInsideNibBoundary checks generated imports.
	// Probe 4: Probe4_InvalidSpecRollsBackOutputs exercises every SPEC error path.
	// Probe 5: Probe5_OfflineGoWorkMemHarnessClosure checks real MemHarness runtime wiring.
	t.Parallel()

	t.Run("Probe1_ConcurrentRunsAreDeterministic", func(t *testing.T) {
		t.Parallel()

		root := repoRoot(t)
		spec := filepath.Join(root, filepath.FromSlash(refTicketSpecRelative))
		const runs = 4
		type target struct {
			goDir  string
			tlaDir string
		}
		targets := make([]target, runs)
		for index := range targets {
			tmp := t.TempDir()
			targets[index] = target{
				goDir:  filepath.Join(tmp, "go"),
				tlaDir: filepath.Join(tmp, "tla"),
			}
		}

		type result struct {
			code     int
			stderr   string
			goFiles  map[string][]byte
			tlaFiles map[string][]byte
			err      error
		}
		results := make([]result, runs)
		var waitGroup sync.WaitGroup
		for index, runTarget := range targets {
			waitGroup.Add(1)
			go func(index int, runTarget target) {
				defer waitGroup.Done()
				var stdout, stderr bytes.Buffer
				code := Options{RepoRoot: root}.Run([]string{
					"--spec", spec,
					"--go-out", runTarget.goDir,
					"--tla-out", runTarget.tlaDir,
				}, &stdout, &stderr)
				goFiles, goErr := readDirFiles(runTarget.goDir)
				if goErr != nil {
					results[index] = result{code: code, stderr: stderr.String(), err: goErr}
					return
				}
				tlaFiles, tlaErr := readDirFiles(runTarget.tlaDir)
				results[index] = result{
					code:     code,
					stderr:   stderr.String(),
					goFiles:  goFiles,
					tlaFiles: tlaFiles,
					err:      tlaErr,
				}
			}(index, runTarget)
		}
		waitGroup.Wait()

		for index, runResult := range results {
			require.NoError(t, runResult.err, "run %d", index)
			require.Equal(t, 0, runResult.code, "run %d stderr: %s", index, runResult.stderr)
			require.Len(t, runResult.goFiles, 2, "run %d Go files", index)
			require.Len(t, runResult.tlaFiles, 2, "run %d TLA files", index)
			if index == 0 {
				continue
			}
			assert.Equal(t, results[0].goFiles, runResult.goFiles, "run %d Go output drifted", index)
			assert.Equal(t, results[0].tlaFiles, runResult.tlaFiles, "run %d TLA output drifted", index)
		}
	})

	t.Run("Probe2_CRLFFingerprintMatchesLF", func(t *testing.T) {
		t.Parallel()

		root := repoRoot(t)
		spec := filepath.Join(root, filepath.FromSlash(refTicketSpecRelative))
		tmp := t.TempDir()
		goDir := filepath.Join(tmp, "go")
		tlaDir := filepath.Join(tmp, "tla")
		code, _, stderr := runSpecgen(t, Options{RepoRoot: root},
			"--spec", spec, "--go-out", goDir, "--tla-out", tlaDir)
		require.Equal(t, 0, code, stderr)

		tlaFiles := snapshotDir(t, tlaDir)
		tlaBytes := tlaFiles["Ticket.tla"]
		cfgBytes := tlaFiles["Ticket.cfg"]
		require.NotEmpty(t, tlaBytes)
		require.NotEmpty(t, cfgBytes)
		assert.NotContains(t, string(tlaBytes), "\r")
		assert.NotContains(t, string(cfgBytes), "\r")

		crlfTLA := bytes.ReplaceAll(tlaBytes, []byte("\n"), []byte("\r\n"))
		crlfCFG := bytes.ReplaceAll(cfgBytes, []byte("\n"), []byte("\r\n"))
		lfFingerprint := tlcrunner.ComputeModelArtifactSHA256(tlaBytes, cfgBytes)
		crlfFingerprint := tlcrunner.ComputeModelArtifactSHA256(crlfTLA, crlfCFG)
		assert.Equal(t, lfFingerprint, crlfFingerprint)
		assert.Equal(t, lfFingerprint, tlcrunner.ModelArtifact{Name: "Ticket", TLA: tlaBytes, CFG: cfgBytes}.Fingerprint())
	})

	t.Run("Probe3_IndependentASTImportBoundary", func(t *testing.T) {
		t.Parallel()

		root := repoRoot(t)
		spec := filepath.Join(root, filepath.FromSlash(refTicketSpecRelative))
		tmp := t.TempDir()
		goDir := filepath.Join(tmp, "go")
		tlaDir := filepath.Join(tmp, "tla")
		code, _, stderr := runSpecgen(t, Options{RepoRoot: root},
			"--spec", spec, "--go-out", goDir, "--tla-out", tlaDir)
		require.Equal(t, 0, code, stderr)

		goFiles := snapshotDir(t, goDir)
		domainImports := parseImportPaths(t, "domain_iface.gen.go", goFiles["domain_iface.gen.go"])
		actorImports := parseImportPaths(t, "ticket_actor.gen.go", goFiles["ticket_actor.gen.go"])
		for _, importPath := range append(domainImports, actorImports...) {
			for _, forbidden := range []string{
				"github.com/lonegunmanb/sofa/internal",
				"github.com/lonegunmanb/sofa/cmd",
				"github.com/lonegunmanb/sofa/tools",
				"github.com/lonegunmanb/sofa/pkg",
			} {
				assert.NotContains(t, importPath, forbidden)
			}
			assert.NotEqual(t, "C", importPath)
		}
		assert.Empty(t, domainImports)
		assert.Contains(t, actorImports, "github.com/dapr/go-sdk/actor")
		assert.Contains(t, actorImports, "github.com/lonegunmanb/sofa/nib/actorrt")
		assert.Contains(t, actorImports, "github.com/lonegunmanb/sofa/nib/protocol")
		for name, raw := range goFiles {
			assertGeneratedImportsAllowed(t, name, raw)
		}
	})

	t.Run("Probe4_InvalidSpecRejectsWithoutResidue", func(t *testing.T) {
		t.Parallel()

		sourceBytes, err := os.ReadFile(filepath.Join(repoRoot(t), filepath.FromSlash(refTicketSpecRelative)))
		require.NoError(t, err)
		source := string(sourceBytes)

		cases := []struct {
			name  string
			code  string
			apply func(string) string
		}{
			{
				name: "SPEC001 for loop",
				code: "SPEC001",
				apply: func(src string) string {
					return replaceOnce(src, refTicketOnClaim, `func OnClaim(s *actorspec.Ctx, ctrl *TicketCtrl, dom TicketDomain, req ClaimRequest) ClaimResponse {
	for index := 0; index < 1; index++ {
		_ = index
	}
	s.Require(ctrl.Status == "IDLE")
	ctrl.Status = "CLAIMED"
	ctrl.Epoch = ctrl.Epoch + 1
	s.ScheduleReminder("ticket-complete", time.Minute, 0)
	return ClaimResponse{Claimed: true}
}
`)
				},
			},
			{
				name: "SPEC002 require after mutation",
				code: "SPEC002",
				apply: func(src string) string {
					return replaceOnce(src, refTicketOnClaim, `func OnClaim(s *actorspec.Ctx, ctrl *TicketCtrl, dom TicketDomain, req ClaimRequest) ClaimResponse {
	ctrl.Status = "CLAIMED"
	s.Require(ctrl.Status == "CLAIMED")
	ctrl.Epoch = ctrl.Epoch + 1
	s.ScheduleReminder("ticket-complete", time.Minute, 0)
	return ClaimResponse{Claimed: true}
}
`)
				},
			},
			{
				name: "SPEC003 non-exhaustive outcome switch",
				code: "SPEC003",
				apply: func(src string) string {
					src = replaceOnce(src,
						"type TicketDomain interface {\n\tactorspec.Domain\n}\n",
						"type TicketOutcome string\n\nconst (\n\tTicketIdle TicketOutcome = \"idle\"\n\tTicketDone TicketOutcome = \"done\"\n)\n\ntype TicketDomain interface {\n\tactorspec.Domain\n\tClassify() TicketOutcome\n}\n")
					return replaceOnce(src, "\ts.Require(ctrl.Status == \"IDLE\")\n\tctrl.Status = \"CLAIMED\"\n",
						"\ts.Require(ctrl.Status == \"IDLE\")\n\tswitch actorspec.Eval[TicketOutcome](dom.Classify()) {\n\tcase TicketIdle:\n\t\tctrl.Status = \"CLAIMED\"\n\t}\n")
				},
			},
			{
				name: "SPEC004 effects without single flight",
				code: "SPEC004",
				apply: func(src string) string {
					src = replaceOnce(src, "\t\"time\"\n\n", "")
					src = addRefTicketEffects(src, "type TicketEffects interface {\n\tactorspec.Effects\n\tNotify(ticketID string) bool\n}\n")
					return replaceOnce(src, refTicketOnClaim, `func OnClaim(s *actorspec.Ctx, ctrl *TicketCtrl, dom TicketDomain, fx TicketEffects, req ClaimRequest) ClaimResponse {
	s.Require(ctrl.Status == "IDLE")
	ok := fx.Notify("t1")
	if ok {
		ctrl.Status = "CLAIMED"
	}
	return ClaimResponse{Claimed: ok}
}
`)
				},
			},
			{
				name: "SPEC005 stale ctrl snapshot",
				code: "SPEC005",
				apply: func(src string) string {
					src = replaceOnce(src, "\t\"time\"\n\n", "")
					src = addRefTicketEffects(src, "type TicketEffects interface {\n\tactorspec.Effects\n\tNotify(ticketID string) bool\n}\n")
					return replaceOnce(src, refTicketOnClaim, `func OnClaim(s *actorspec.Ctx, ctrl *TicketCtrl, dom TicketDomain, fx TicketEffects, req ClaimRequest) ClaimResponse {
	s.SingleFlight()
	status := ctrl.Status
	s.Require(status == "IDLE")
	ok := fx.Notify(status)
	if ok {
		ctrl.Status = status
	}
	return ClaimResponse{Claimed: ok}
}
`)
				},
			},
			{
				name: "SPEC006 self callback in single flight",
				code: "SPEC006",
				apply: func(src string) string {
					src = replaceOnce(src, "\t\"time\"\n\n", "")
					src = addRefTicketEffects(src, "type TicketEffects interface {\n\tactorspec.Effects\n\t//tla:rpc target=TicketActor.Complete\n\tCallOwner(ticketID string) bool\n}\n")
					return replaceOnce(src, refTicketOnClaim, `func OnClaim(s *actorspec.Ctx, ctrl *TicketCtrl, dom TicketDomain, fx TicketEffects, req ClaimRequest) ClaimResponse {
	s.SingleFlight()
	s.Require(ctrl.Status == "IDLE")
	ok := fx.CallOwner("t1")
	return ClaimResponse{Claimed: ok}
}
`)
				},
			},
			{
				name: "SPEC007 model bound in guard",
				code: "SPEC007",
				apply: func(src string) string {
					src = replaceOnce(src, "type ClaimRequest struct{}\n", "type ClaimRequest struct{}\n\nconst MaxEpoch = 2\n")
					return replaceOnce(src, "\ts.Require(ctrl.Status == \"IDLE\")\n",
						"\ts.Require(ctrl.Status == \"IDLE\")\n\ts.Require(ctrl.Epoch <= MaxEpoch)\n")
				},
			},
			{
				name: "SPEC008 domain resp without mutation",
				code: "SPEC008",
				apply: func(src string) string {
					return src + "\n//sofa:rpc method=Report req=CompleteRequest resp=CompleteResponse\nfunc OnReport(s *actorspec.Ctx, ctrl *TicketCtrl, dom TicketDomain, req CompleteRequest) CompleteResponse {\n\treturn actorspec.DomainResp[CompleteResponse]()\n}\n"
				},
			},
		}

		for _, testCase := range cases {
			t.Run(testCase.name, func(t *testing.T) {
				t.Parallel()

				mutated := testCase.apply(source)
				require.NotEqual(t, source, mutated, "mutation %s did not change the spec", testCase.name)

				root := t.TempDir()
				writeIsolatedModule(t, root)
				specPath := filepath.Join(root, "refticket", "ticket_spec.go")
				require.NoError(t, os.MkdirAll(filepath.Dir(specPath), 0o755))
				require.NoError(t, os.WriteFile(specPath, []byte(mutated), 0o600))

				outRoot := t.TempDir()
				goOut := filepath.Join(outRoot, "go")
				tlaOut := filepath.Join(outRoot, "tla")
				code, stdout, stderr := runSpecgen(t, Options{RepoRoot: root},
					"--spec", specPath, "--check", "--go-out", goOut, "--tla-out", tlaOut)
				assert.Equal(t, 1, code, "stdout: %s\nstderr: %s", stdout, stderr)
				assert.Contains(t, stderr, "["+testCase.code+"]")
				assert.Empty(t, snapshotDir(t, goOut))
				assert.Empty(t, snapshotDir(t, tlaOut))
			})
		}
	})

	t.Run("Probe5_OfflineGoWorkMemHarnessClosure", func(t *testing.T) {
		t.Parallel()

		root := repoRoot(t)
		spec := filepath.Join(root, filepath.FromSlash(refTicketSpecRelative))
		tmp := t.TempDir()
		goDir := filepath.Join(tmp, "generated")
		code, _, stderr := runSpecgen(t, Options{RepoRoot: root}, "--spec", spec, "--go-out", goDir)
		require.Equal(t, 0, code, stderr)

		goFiles := snapshotDir(t, goDir)
		require.Len(t, goFiles, 2)
		for name, raw := range goFiles {
			require.NoError(t, os.WriteFile(filepath.Join(tmp, name), raw, 0o600), name)
		}
		require.NoError(t, os.WriteFile(filepath.Join(tmp, "fixture.go"), []byte(offlineRefTicketFixture), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(tmp, "ticket_actor_test.go"), []byte(offlineRefTicketMemHarnessTest), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(tmp, "go.mod"), []byte(offlineRefTicketGoMod), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(tmp, "go.work"), []byte(offlineRefTicketGoWork(root)), 0o600))
		repoSum, err := os.ReadFile(filepath.Join(root, "go.sum"))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(tmp, "go.sum"), repoSum, 0o600))

		transcript := runOfflineRefTicketMemHarness(t, tmp, "GOFLAGS=-run=TestStage0Codegen_Adversarial")
		require.NoError(t, validateMemHarnessTranscript(transcript), "transcript:\n%s", transcript)
	})
}

func runOfflineRefTicketMemHarness(t *testing.T, workDir string, extraEnv ...string) []byte {
	t.Helper()
	overrides := append([]string{
		"CGO_ENABLED=0",
		"GOWORK=" + filepath.Join(workDir, "go.work"),
		"GOPROXY=off",
	}, extraEnv...)
	cmd := exec.CommandContext(t.Context(), "go", "test", "-json", "-count=1", "-run", "^"+refTicketMemHarnessTestName+"$", ".")
	cmd.Dir = workDir
	cmd.Env = envWithOverrides(os.Environ(), overrides...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	require.NoError(t, err, "offline go.work MemHarness closure failed:\nstdout:\n%s\nstderr:\n%s", stdout.String(), stderr.String())
	return stdout.Bytes()
}

func envWithOverrides(base []string, overrides ...string) []string {
	keys := make(map[string]bool, len(overrides))
	for _, override := range overrides {
		key, _, _ := strings.Cut(override, "=")
		keys[strings.ToUpper(key)] = true
	}
	merged := make([]string, 0, len(base)+len(overrides))
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if ok && keys[strings.ToUpper(key)] {
			continue
		}
		merged = append(merged, entry)
	}
	return append(merged, overrides...)
}

func validateMemHarnessTranscript(transcript []byte) error {
	scanner := bufio.NewScanner(bytes.NewReader(transcript))
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	sawPass := false
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var event struct {
			Action string `json:"Action"`
			Test   string `json:"Test"`
		}
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			return fmt.Errorf("decode go test JSON transcript: %w", err)
		}
		if event.Action == "pass" && event.Test == refTicketMemHarnessTestName {
			sawPass = true
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("scan go test JSON transcript: %w", err)
	}
	if !sawPass {
		return fmt.Errorf("go test transcript has no pass event for %s", refTicketMemHarnessTestName)
	}
	return nil
}

func replaceOnce(src, old, replacement string) string {
	return strings.Replace(src, old, replacement, 1)
}

func addRefTicketEffects(src, iface string) string {
	return replaceOnce(src,
		"type TicketDomain interface {\n\tactorspec.Domain\n}\n",
		"type TicketDomain interface {\n\tactorspec.Domain\n}\n\n"+iface)
}

func parseImportPaths(t *testing.T, name string, src []byte) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, src, parser.ImportsOnly)
	require.NoError(t, err, name)
	paths := make([]string, 0, len(file.Imports))
	for _, imported := range file.Imports {
		importPath, unquoteErr := strconv.Unquote(imported.Path.Value)
		require.NoError(t, unquoteErr, name)
		paths = append(paths, importPath)
	}
	return paths
}

func assertGeneratedImportsAllowed(t *testing.T, name string, src []byte) {
	t.Helper()
	for _, importPath := range parseImportPaths(t, name, src) {
		for _, forbidden := range []string{
			"github.com/lonegunmanb/sofa/internal",
			"github.com/lonegunmanb/sofa/cmd",
			"github.com/lonegunmanb/sofa/tools",
			"github.com/lonegunmanb/sofa/pkg",
		} {
			assert.NotContains(t, importPath, forbidden, "%s imports forbidden path %s", name, importPath)
		}
		assert.NotEqual(t, "C", importPath, "%s must not import CGo", name)
		firstSegment, _, _ := strings.Cut(importPath, "/")
		if !strings.Contains(firstSegment, ".") {
			continue
		}
		assert.True(t,
			strings.HasPrefix(importPath, "github.com/lonegunmanb/sofa/nib/") || importPath == "github.com/dapr/go-sdk/actor",
			"%s has unexpected non-stdlib import %s", name, importPath)
	}
}

const offlineRefTicketFixture = `package refticket

type TicketDomain struct{}

type ClaimRequest struct{}

type ClaimResponse struct {
	Claimed bool
}

type CompleteRequest struct{}

type CompleteResponse struct {
	Done bool
}
`

const offlineRefTicketMemHarnessTest = `package refticket

import (
	"errors"
	"testing"

	"github.com/lonegunmanb/sofa/nib/actorrt"
)

func TestRefTicketMemHarnessFlow(t *testing.T) {
	ctx := t.Context()
	h := actorrt.NewMemHarness()
	cfg := actorrt.Config[TicketCtrl, TicketDomain]{
		ActorType:         "TicketActor",
		ReminderScheduler: h.ReminderScheduler(),
		Fallback:          h.Fallback(),
		InvariantHook: func(TicketCtrl, TicketDomain) error {
			return nil
		},
	}
	actor := NewTicketActor("t1", cfg)
	actor.SetStateManager(h.StateManager())

	resp, err := actor.Claim(ctx, ClaimRequest{})
	if err != nil {
		t.Fatalf("Claim: %v", err)
	}
	if !resp.Claimed {
		t.Fatalf("Claim response = %+v, want Claimed=true", resp)
	}
	reminders := h.ReminderScheduler().RegisteredFor("TicketActor", "t1")
	if len(reminders) != 1 || reminders[0] != "ticket-complete" {
		t.Fatalf("reminders = %v, want [ticket-complete]", reminders)
	}

	reloaded := h.StateManager().SimulateDeactivate()
	claimedEnv, err := actorrt.LoadEnvelope[TicketCtrl, TicketDomain](ctx, reloaded)
	if err != nil {
		t.Fatalf("LoadEnvelope after Claim: %v", err)
	}
	if claimedEnv.Control.Status != "CLAIMED" || claimedEnv.Control.Epoch != 1 {
		t.Fatalf("persisted after Claim = %+v, want CLAIMED/epoch 1", claimedEnv.Control)
	}
	reborn := NewTicketActor("t1", cfg)
	reborn.SetStateManager(reloaded)
	if _, err := reborn.Claim(ctx, ClaimRequest{}); !errors.Is(err, actorrt.ErrGuardRejected) {
		t.Fatalf("reloaded Claim error = %v, want ErrGuardRejected", err)
	}
	handled, err := reborn.DispatchReminder(ctx, "ticket-complete", []byte("{}"))
	if err != nil {
		t.Fatalf("DispatchReminder(ticket-complete): %v", err)
	}
	if !handled {
		t.Fatalf("DispatchReminder(ticket-complete) handled = false, want true")
	}

	doneState := reloaded.SimulateDeactivate()
	doneEnv, err := actorrt.LoadEnvelope[TicketCtrl, TicketDomain](ctx, doneState)
	if err != nil {
		t.Fatalf("LoadEnvelope after reminder: %v", err)
	}
	if doneEnv.Control.Status != "DONE" || doneEnv.Control.Epoch != 2 {
		t.Fatalf("persisted after reminder = %+v, want DONE/epoch 2", doneEnv.Control)
	}
	final := NewTicketActor("t1", cfg)
	final.SetStateManager(doneState.SimulateDeactivate())
	if _, err := final.Claim(ctx, ClaimRequest{}); !errors.Is(err, actorrt.ErrGuardRejected) {
		t.Fatalf("final Claim error = %v, want ErrGuardRejected", err)
	}
	if _, err := final.Complete(ctx, CompleteRequest{}); !errors.Is(err, actorrt.ErrGuardRejected) {
		t.Fatalf("final Complete error = %v, want ErrGuardRejected", err)
	}
}
`

const offlineRefTicketGoMod = `module example.com/reftickettest

go 1.27.3

require (
	github.com/dapr/go-sdk v1.16.0
	github.com/lonegunmanb/sofa v0.3.0
)
`

func offlineRefTicketGoWork(repoRoot string) string {
	return "go 1.27.3\n\nuse (\n\t" + strconv.Quote(filepath.ToSlash(repoRoot)) + "\n\t.\n)\n"
}
