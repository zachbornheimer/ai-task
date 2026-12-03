package verification

import (
	"github.com/zachbornheimer/ai-task/internal/fault"
	"github.com/zachbornheimer/ai-task/internal/proof"
)

// ProofCheckID names the gate derived from a task's Proof.
const ProofCheckID = "proof"

// RegressionCheckID names the gate derived from a task's regression proof.
const RegressionCheckID = "regression"

// RegressionGate turns a task's regression proof into its required check.
func RegressionGate(spec proof.ProofSpec) (CheckSpec, error) {
	c, err := ProofGate(spec)
	c.ID = RegressionCheckID
	return c, err
}

// ProofGate turns a task's Proof into the required check verification runs.
func ProofGate(spec proof.ProofSpec) (CheckSpec, error) {
	preset, ok := proof.DefaultRegistry().Lookup(spec.Preset)
	if !ok {
		return CheckSpec{}, fault.New(fault.CodeInvalidInput, "proof %s: preset is not registered", spec)
	}
	if _, inProcess := preset.(proof.Evaluator); inProcess {
		return CheckSpec{ID: ProofCheckID, Eval: &spec, Required: true}, nil
	}
	argv, err := preset.Argv(spec, proof.Env{})
	if err != nil {
		return CheckSpec{}, err
	}
	return CheckSpec{ID: ProofCheckID, Command: argv, Dir: spec.Options[proof.DirOption], Required: true}, nil
}
