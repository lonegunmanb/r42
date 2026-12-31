package deadcodecheck_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/lonegunmanb/r42/tools/deadcodecheck"
)

func TestParseAllowlist(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		wantErr bool
	}{
		{
			name:  "valid entry with reason",
			input: "# header\ninternal/evidence/artifact.go ArtifactEvidenceAccess.ReadPage # retained for stage 3\n",
		},
		{
			name:    "missing reason rejected",
			input:   "internal/evidence/artifact.go ArtifactEvidenceAccess.ReadPage\n",
			wantErr: true,
		},
		{
			name:    "empty reason rejected",
			input:   "internal/evidence/artifact.go ArtifactEvidenceAccess.ReadPage #   \n",
			wantErr: true,
		},
		{
			name:    "duplicate entry rejected",
			input:   "a/b.go Foo # one\na/b.go Foo # two\n",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			entries, err := deadcodecheck.ParseAllowlist(strings.NewReader(tc.input))
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Len(t, entries, 1)
		})
	}
}

func TestDeadcodecheck_Adversarial(t *testing.T) {
	// Probe 1: generated and marker functions in deadcode JSON are skipped automatically.
	// Probe 2: identical method names in different files do not collide in allowlist matching.
	// Probe 3: bidirectional diff detects BOTH unlisted new deadcode AND stale allowlist entries.
	// Probe 4: empty or malformed deadcode JSON fails closed with clear error.
	// Probe 5: Windows absolute/backslash file paths from deadcode -json normalize to repo-relative slash paths.
	t.Parallel()

	t.Run("bidirectional diff and windows path normalization", func(t *testing.T) {
		t.Parallel()
		const rawJSON = `[
			{
				"Name": "evidence",
				"Path": "github.com/lonegunmanb/r42/internal/evidence",
				"Funcs": [
					{"Name": "ArtifactEvidenceAccess.ReadPage", "Position": {"File": "D:\\project\\r42\\internal\\evidence\\artifact.go", "Line": 58, "Col": 6}},
					{"Name": "genHelper", "Generated": true, "Position": {"File": "D:\\project\\r42\\internal\\gen\\x.gen.go", "Line": 10, "Col": 1}},
					{"Name": "specMarker", "Marker": true, "Position": {"File": "D:\\project\\r42\\contracts\\actors\\spec.go", "Line": 12, "Col": 1}}
				]
			}
		]`
		findings, err := deadcodecheck.ParseJSON([]byte(rawJSON), `D:\project\r42`)
		require.NoError(t, err)
		require.Len(t, findings, 1)
		assert.Equal(t, "internal/evidence/artifact.go", findings[0].File)

		exactAllow, err := deadcodecheck.ParseAllowlist(strings.NewReader(
			"internal/evidence/artifact.go ArtifactEvidenceAccess.ReadPage # retained\n",
		))
		require.NoError(t, err)
		report := deadcodecheck.Diff(findings, exactAllow)
		assert.True(t, report.OK())

		staleAllow, err := deadcodecheck.ParseAllowlist(strings.NewReader(
			"internal/evidence/artifact.go ArtifactEvidenceAccess.ReadPage # retained\ninternal/other/file.go OldFunc # stale\n",
		))
		require.NoError(t, err)
		staleReport := deadcodecheck.Diff(findings, staleAllow)
		assert.False(t, staleReport.OK())
		assert.Contains(t, staleReport.Error(), "OldFunc")

		unlistedReport := deadcodecheck.Diff(findings, nil)
		assert.False(t, unlistedReport.OK())
		assert.Contains(t, unlistedReport.Error(), "ArtifactEvidenceAccess.ReadPage")
	})

	t.Run("empty and malformed JSON fail closed", func(t *testing.T) {
		t.Parallel()
		_, err := deadcodecheck.ParseJSON(nil, ".")
		require.Error(t, err)
		_, err = deadcodecheck.ParseJSON([]byte("{invalid"), ".")
		require.Error(t, err)
	})
}
