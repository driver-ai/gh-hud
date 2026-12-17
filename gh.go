package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// callLimit bounds one command. Each is one request to GitHub, or one page
// of a list, and the slowest take a few seconds. One still going after this
// is stuck, on a network that went away for instance, and would otherwise
// leave its collection running, and the menu's first answer waiting, for as
// long as gh hud runs. The history copy's fetch runs git apart from this,
// under its own limits.
const callLimit = 2 * time.Minute

// Every GitHub call goes through the user's own `gh`, so this tool never
// holds a token and sees exactly what the signed-in user can see. A command
// that fails still returns what it printed, which for gh can be GitHub's
// answer to a query that was only partly answered.
func run(ctx context.Context, dir string, name string, args ...string) ([]byte, error) {
	limited, cancel := context.WithTimeout(ctx, callLimit)
	defer cancel()
	cmd := exec.CommandContext(limited, name, args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		detail := strings.TrimSpace(stderr.String())
		if limited.Err() == context.DeadlineExceeded && ctx.Err() == nil {
			detail = "no answer after " + callLimit.String()
		} else if detail == "" {
			detail = err.Error()
		}
		return out, fmt.Errorf("%s %s: %s", name, firstArgs(args), detail)
	}
	return out, nil
}

func firstArgs(args []string) string {
	if len(args) > 3 {
		args = args[:3]
	}
	return strings.Join(args, " ")
}

func ghJSON(ctx context.Context, out any, args ...string) error {
	raw, err := run(ctx, "", "gh", args...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("gh %s: unreadable answer: %w", firstArgs(args), err)
	}
	return nil
}

func graphql(ctx context.Context, query string, vars map[string]string, out any) error {
	var envelope struct {
		Data json.RawMessage `json:"data"`
	}
	if err := ghJSON(ctx, &envelope, graphqlArgs(query, vars)...); err != nil {
		return err
	}
	return json.Unmarshal(envelope.Data, out)
}

func graphqlArgs(query string, vars map[string]string) []string {
	args := []string{"api", "graphql", "-f", "query=" + query}
	for key, value := range vars {
		if value != "" {
			args = append(args, "-f", key+"="+value)
		}
	}
	return args
}

// graphqlPartial is graphql for a query that asks for several things at once
// by alias or id, any of which may be gone or hidden: a pull request in a
// repository deleted since a search listed it (NOT_FOUND), or one in an
// organization that the token gh signs in with may not read, such as one that
// enforces SAML single sign-on the token was not authorized for (FORBIDDEN).
// GitHub then answers with the rest, those as null, and an error for each,
// which gh reports as a failure. The answer is used, the caller skips the
// nulls, and the paths of the FORBIDDEN errors are returned so a caller can
// tell what could not be read from what is not there. Any other error, such
// as a timeout or the rate limit, fails as it does with graphql: it could
// leave out more than the missing things.
func graphqlPartial(ctx context.Context, query string, vars map[string]string, out any) ([][]any, error) {
	raw, err := run(ctx, "", "gh", graphqlArgs(query, vars)...)
	var answer struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Type string `json:"type"`
			Path []any  `json:"path"`
		} `json:"errors"`
	}
	if err != nil {
		if json.Unmarshal(raw, &answer) != nil || len(answer.Errors) == 0 || len(answer.Data) == 0 || string(answer.Data) == "null" {
			return nil, err
		}
		var forbidden [][]any
		for _, problem := range answer.Errors {
			switch problem.Type {
			case "NOT_FOUND":
			case "FORBIDDEN":
				forbidden = append(forbidden, problem.Path)
			default:
				return nil, err
			}
		}
		return forbidden, json.Unmarshal(answer.Data, out)
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, fmt.Errorf("gh api graphql: unreadable answer: %w", err)
	}
	return nil, json.Unmarshal(answer.Data, out)
}
