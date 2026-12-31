package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/ai-workkit/bot-record/record"
	"github.com/ai-workkit/deploy-check/promote"
	deployreport "github.com/ai-workkit/deploy-check/report"
	"github.com/ai-workkit/deploy-check/run"
	"github.com/ai-workkit/deploy-check/runrecord"
)

const proposalFile = "proposal.json"

// proposeCommand는 --out의 report.json이 통과일 때 proposal.json을 만든다. 제출과 승격은 하지 않는다.
func proposeCommand(args []string, stdout, stderr io.Writer) int {
	var q promote.Request
	var cmd runrecord.Command
	fs := newFlagSet("deploycheck propose", stderr)
	fs.StringVar(&q.Service, "service", "", "Service object id, service:<key> (required)")
	fs.StringVar(&q.CheckRun, "check-run", "", "CheckRun object id, check_run:<key> (required)")
	fs.StringVar(&q.FromEnv, "from-env", "", "environment the image was checked in (required)")
	fs.StringVar(&q.ToEnv, "to-env", "", "environment to promote to (required)")
	fs.StringVar(&cmd.BotVersion, "bot-version", "", "version of this bot (required)")
	fs.StringVar(&cmd.Trigger, "trigger", "", "human, schedule, interject or bot (required)")
	fs.StringVar(&cmd.DataScope, "data-scope", "", "data at the target, internal only (required)")
	out := fs.String("out", "out", "directory with report.json and the files it was made from")
	parseErr := fs.Parse(args)
	if errors.Is(parseErr, flag.ErrHelp) {
		return exitUsage
	}
	fail := func(code int, err error) int {
		printError(stderr, err.Error())
		return code
	}
	// 이번 실행이 제안하지 못해도 이전 제안이 제출되지 않게 인자를 보기 전에 지운다.
	if err := run.RemoveFile(flagValue(fs, args, "out"), proposalFile); err != nil {
		return fail(exitRecord, err)
	}
	if parseErr != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		return fail(exitUsage, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	}
	if err := errors.Join(q.Check(), runrecord.CheckCaller(cmd.BotVersion, cmd.Trigger, cmd.DataScope)); err != nil {
		return fail(exitUsage, err)
	}

	cmd.StartedAt = time.Now().UTC()
	r, err := deployreport.Load(*out)
	if err != nil {
		return fail(exitUsage, fmt.Errorf("propose: %w", err))
	}
	p, notEligible := promote.New(r, q)
	cmd.FinishedAt = time.Now().UTC()
	cmd.Kind, cmd.ExpectedSource, cmd.RuleVersion = "proposal", r.Expect.ExpectedSource, r.Expect.SuiteDigest
	cmd.Service, cmd.TargetVersion = r.Service, r.TargetVersion
	cmd.Verdict, cmd.Reason = r.Verdict, r.Reason
	cmd.Extra = record.Span{"bot.deploy_check.proposed": notEligible == nil}
	if notEligible != nil {
		if err := appendNotesSpan(*out, cmd); err != nil {
			return fail(exitRecord, err)
		}
		_, _ = fmt.Fprintf(stdout, "propose: not written%s\n", reasonSuffix(r.Reason))
		code := exitFail
		if r.Verdict == run.Undecidable {
			code = exitUndecidable
		}
		return fail(code, notEligible)
	}

	cmd.Proposed = &record.ProposedAction{Action: p.ActionType, Target: p.Params.Service, Reason: p.Reason}
	if err := saveProposal(*out, cmd, p); err != nil {
		return fail(exitRecord, err)
	}
	_, _ = fmt.Fprintf(stdout, "propose: %s\n", p.ActionType)
	return exitPass
}

// saveProposal은 span을 남긴 제안만 proposal.json이 되게 한다.
func saveProposal(dir string, cmd runrecord.Command, p promote.Proposal) error {
	span, err := runrecord.CommandSpan(cmd)
	if err != nil {
		return err
	}
	pending, err := run.PrepareJSON(dir, proposalFile, p)
	if err != nil {
		return err
	}
	if err := runrecord.Append(filepath.Join(dir, "spans.jsonl"), span); err != nil {
		return errors.Join(err, pending.Discard())
	}
	return pending.Commit()
}
