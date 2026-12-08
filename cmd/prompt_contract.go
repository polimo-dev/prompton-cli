package cmd

import (
	"context"
	"encoding/json"

	"github.com/spf13/cobra"

	"github.com/polimo-dev/prompton-cli/internal/api"
	"github.com/polimo-dev/prompton-cli/internal/meta"
	"github.com/polimo-dev/prompton-cli/internal/output"
)

func newPromptContractCommand(g *globals) *cobra.Command {
	var candidateFile string
	cmd := &cobra.Command{
		Use:   "contract <key>",
		Short: "Inspect response contracts, or retire and reactivate contract versions",
		Long: `Show, as JSON, the live content and response_contract of every deployed
environment and active contract, the current draft, and provider response
formats. "contracts" says for each active contract whether it is live in
production and which breaking_changes the candidate (without one, the draft)
would bring; "next_contract" is the number a new contract would get.

Use --candidate-file to also inspect an unapplied conversion or proposed edit.
The file must contain a JSON object with kind (chat or decision), optional engine
(liquid or raw), and messages for chat or decision: {state, questions} for decision.
A chat candidate may also carry output and tools. Use "-" to read stdin. Inspection
never saves a draft, deploys, or calls an LLM.

The retire and reactivate subcommands do change what is served. To inspect a prompt
whose key is "retire" or "reactivate", put "--" before the key.`,
		Example: "  " + meta.Name + " prompt contract support_reply --json\n" +
			"  " + meta.Name + " prompt contract support_reply --candidate-file migration-candidate.json --json",
		Args: exactArgs(1, "<key>"),
		RunE: func(cmd *cobra.Command, args []string) error {
			var candidate json.RawMessage
			if cmd.Flags().Changed("candidate-file") {
				if candidateFile == "" {
					return usagef("--candidate-file must be a file path or \"-\" for stdin")
				}
				raw, err := readInput(candidateFile, g.in)
				if err != nil {
					return err
				}
				if err := validateContractCandidate(raw, candidateFile); err != nil {
					return err
				}
				candidate = raw
			}
			client, _, err := g.client()
			if err != nil {
				return err
			}
			org, project, err := g.scope()
			if err != nil {
				return err
			}
			contract, err := client.InspectPromptContract(cmd.Context(), org, project, args[0], candidate)
			if err != nil {
				return err
			}
			return g.printer().PrintJSON(contract)
		},
	}
	cmd.Flags().StringVar(&candidateFile, "candidate-file", "", "proposed content JSON to inspect without saving (\"-\" for stdin)")
	cmd.AddCommand(newContractRetireCommand(g), newContractReactivateCommand(g))
	return cmd
}

func newContractRetireCommand(g *globals) *cobra.Command {
	return newContractStateCommand(g, &cobra.Command{
		Use:   "retire <key>",
		Short: "Stop serving one contract of a prompt",
		Long: `Retire a contract once no released app asks for it. It stops being served in every
environment: apps that request it get 404, and it takes no deployment, promotion,
or rollback until reactivated. Check its config fetches in the Deployments tab of
the web app first. Repeating the command changes nothing.`,
		Example: "  " + meta.Name + " prompt contract retire support_reply --contract 1",
	}, (*api.Client).RetireContract)
}

func newContractReactivateCommand(g *globals) *cobra.Command {
	return newContractStateCommand(g, &cobra.Command{
		Use:     "reactivate <key>",
		Short:   "Serve a retired contract again",
		Long:    `Reactivate a retired contract. It is served again with the revisions it had.`,
		Example: "  " + meta.Name + " prompt contract reactivate support_reply --contract 1",
	}, (*api.Client).ReactivateContract)
}

type contractChange func(*api.Client, context.Context, string, string, string, int) (*api.ContractSummary, error)

func newContractStateCommand(g *globals, cmd *cobra.Command, change contractChange) *cobra.Command {
	var contract int
	cmd.Args = exactArgs(1, "<key>")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if !cmd.Flags().Changed("contract") {
			return usagef("--contract is required: the contract number")
		}
		if err := checkContractFlag(cmd, contract); err != nil {
			return err
		}
		client, _, err := g.client()
		if err != nil {
			return err
		}
		org, project, err := g.scope()
		if err != nil {
			return err
		}
		summary, err := change(client, cmd.Context(), org, project, args[0], contract)
		if err != nil {
			return err
		}
		p := g.printer()
		if g.asJSON {
			return p.PrintJSON(summary)
		}
		status := "active"
		if summary.RetiredAt != nil {
			status = "retired " + output.Date(*summary.RetiredAt)
		}
		p.Fields([][2]string{
			{"Prompt", args[0]},
			{"Contract", contractCell(summary.Version)},
			{"Status", status},
		})
		return nil
	}
	cmd.Flags().IntVar(&contract, "contract", 0, "contract number")
	return cmd
}

func validateContractCandidate(raw []byte, name string) error {
	var content map[string]json.RawMessage
	if err := json.Unmarshal(raw, &content); err != nil || content == nil {
		return usagef("%s: candidate must be a JSON object", name)
	}
	var kind string
	if err := json.Unmarshal(content["kind"], &kind); err != nil || (kind != "chat" && kind != "decision") {
		return usagef("%s: candidate kind must be chat or decision", name)
	}
	if kind == "decision" {
		var decision map[string]json.RawMessage
		if err := json.Unmarshal(content["decision"], &decision); err != nil || decision == nil {
			return usagef("%s: decision candidate requires a decision object with state and questions", name)
		}
	} else {
		var messages []json.RawMessage
		if err := json.Unmarshal(content["messages"], &messages); err != nil || len(messages) == 0 {
			return usagef("%s: chat candidate requires a non-empty messages array", name)
		}
	}
	return nil
}
