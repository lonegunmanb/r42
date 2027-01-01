package applyeval

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/lonegunmanb/hclfuncs"
	"github.com/lonegunmanb/r42/internal/config"
	researchspec "github.com/lonegunmanb/r42/internal/research/spec"
	"github.com/zclconf/go-cty/cty"
	"github.com/zclconf/go-cty/cty/function"
)

var impureHCLFunctions = []string{
	"file",
	"fileexists",
	"fileset",
	"filebase64",
	"filemd5",
	"filesha1",
	"filesha256",
	"filesha512",
	"templatefile",
	"abspath",
	"pathexpand",
	"env",
	"consul_key",
	"vault",
	"timestamp",
	"legacy_isotime",
	"legacy_strftime",
	"uuid",
	"uuidv4",
	"bcrypt",
}

var pureConfigFunctions = []string{
	"one",
	"tool_name",
	"jsondecodewithtype",
}

// PureFunctions returns the deterministic, zero-I/O function table used by the
// non-blocking apply evaluator. Host filesystem, environment, network, random,
// and wall-clock functions are explicitly excluded.
func PureFunctions(logicalRunWD string) map[string]function.Function {
	functions := hclfuncs.Functions("")
	for _, name := range impureHCLFunctions {
		delete(functions, name)
	}
	configFunctions := config.Functions()
	for _, name := range pureConfigFunctions {
		if fn, ok := configFunctions[name]; ok {
			functions[name] = fn
		}
	}
	delete(functions, "cwd")
	delete(functions, "local_timestamp")

	functions["artifact"] = researchspec.ArtifactReferenceFunction(nil)
	functions["run_wd"] = logicalWorkingDirectoryFunction("run_wd", logicalRunWD)
	functions["block_wd"] = logicalWorkingDirectoryFunction("block_wd", logicalRunWD)
	return functions
}

func logicalWorkingDirectoryFunction(name, logicalRunWD string) function.Function {
	return function.New(&function.Spec{
		Params: []function.Parameter{},
		Type:   function.StaticReturnType(cty.String),
		Impl: func([]cty.Value, cty.Type) (cty.Value, error) {
			if strings.TrimSpace(logicalRunWD) == "" {
				return cty.NilVal, fmt.Errorf("%s requires a logical run working directory", name)
			}
			return cty.StringVal(strings.ReplaceAll(logicalRunWD, `\`, "/")), nil
		},
	})
}

func blockWorkspacePath(logicalRunWD, address string) (string, error) {
	if strings.TrimSpace(logicalRunWD) == "" {
		return "", fmt.Errorf("block_wd requires a logical run working directory")
	}
	if strings.TrimSpace(address) == "" {
		return "", fmt.Errorf("block_wd requires a block address")
	}
	runWD := strings.ReplaceAll(logicalRunWD, `\`, "/")
	digest := sha256.Sum256([]byte(address))
	return path.Join(runWD, "blocks", hex.EncodeToString(digest[:])), nil
}

func contextWithBlockWorkingDirectory(evalCtx *hcl.EvalContext, address string) (*hcl.EvalContext, error) {
	if evalCtx == nil {
		return nil, fmt.Errorf("evaluation context is required")
	}
	runWD, err := logicalRunWorkingDirectory(evalCtx)
	if err != nil {
		return nil, err
	}
	workspace, err := blockWorkspacePath(runWD, address)
	if err != nil {
		return nil, err
	}
	child := evalCtx.NewChild()
	child.Functions = map[string]function.Function{
		"block_wd": logicalWorkingDirectoryFunction("block_wd", workspace),
	}
	return child, nil
}

func logicalRunWorkingDirectory(evalCtx *hcl.EvalContext) (string, error) {
	runWDFunction, ok := lookupFunction(evalCtx, "run_wd")
	if !ok {
		return "", fmt.Errorf("run_wd requires a logical run working directory")
	}
	value, err := runWDFunction.Call(nil)
	if err != nil {
		return "", err
	}
	unmarked, _ := value.UnmarkDeep()
	if !unmarked.IsWhollyKnown() || unmarked.IsNull() || !unmarked.Type().Equals(cty.String) {
		return "", fmt.Errorf("run_wd requires a known logical run working directory")
	}
	return unmarked.AsString(), nil
}

func lookupFunction(evalCtx *hcl.EvalContext, name string) (function.Function, bool) {
	for current := evalCtx; current != nil; current = current.Parent() {
		if fn, ok := current.Functions[name]; ok {
			return fn, true
		}
	}
	return function.Function{}, false
}
