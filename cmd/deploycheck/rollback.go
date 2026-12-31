package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ai-workkit/bot-record/record"
	"github.com/ai-workkit/deploy-check/compare"
	"github.com/ai-workkit/deploy-check/rollback"
	"github.com/ai-workkit/deploy-check/run"
	"github.com/ai-workkit/deploy-check/runrecord"
)

const rollbackFile = "rollback.json"

// rollbackMeanings는 판정을 사람이 읽을 말로 바꾼다.
var rollbackMeanings = map[run.Verdict]string{
	run.Pass:        "되돌려도 됨",
	run.Fail:        "되돌리면 깨짐",
	run.Undecidable: "확인 못 함",
}

func rollbackCheckCommand(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	return checkRollback(ctx, args, getenv, stdout, stderr, rollback.Run)
}

func checkRollback(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer,
	r func(context.Context, rollback.Config) (rollback.Report, error),
) int {
	var c rollback.Config
	var cmd runrecord.Command
	var migrations []string
	fs := newFlagSet("deploycheck rollback-check", stderr)
	requests := fs.String("requests", "", "requests file with at least one write and one read (required)")
	fs.StringVar(&c.Template, "db-template", "", "template database with the old schema, tables owned by the run account (required)")
	fs.Func("migration", "SQL file of the new version, repeat in order", func(path string) error {
		migrations = append(migrations, path)
		return nil
	})
	stores := fs.String("stores", "", "stores both versions share: postgres,cache,queue (required)")
	fs.StringVar(&c.OldVersion, "old-version", "", "version to roll back to (required)")
	fs.StringVar(&c.TargetVersion, "target-version", "", "new version (required)")
	fs.StringVar(&cmd.BotVersion, "bot-version", "", "version of this bot (required)")
	fs.StringVar(&cmd.Trigger, "trigger", "", "human, schedule, interject or bot (required)")
	fs.StringVar(&cmd.DataScope, "data-scope", "", "data in the template, internal only (required)")
	fs.IntVar(&c.Repeat, "repeat", 2, "times the requests are sent in each phase, 1 to 10")
	fs.DurationVar(&c.Timeout, "timeout", 5*time.Minute, "limit for the whole check, at most 30m")
	out := fs.String("out", "out", "directory for rollback.json and spans.jsonl")
	// 첫 -- 뒤는 옛 버전, 둘째 -- 뒤는 새 버전의 프로그램과 인자라 플래그로 읽지 않는다.
	var programs []string
	separator := slices.Index(args, "--")
	if separator >= 0 {
		args, programs = args[:separator], args[separator+1:]
	}
	parseErr := fs.Parse(args)
	if errors.Is(parseErr, flag.ErrHelp) {
		return exitUsage
	}
	fail := func(code int, err error) int {
		printError(stderr, err.Error())
		return code
	}
	dir := *out
	if parseErr != nil || separator >= 0 {
		dir = flagValue(fs, args, "out")
	}
	// 이번 실행이 결과를 남기지 못해도 이전 통과 결과가 읽히지 않게 먼저 지운다.
	if err := removeOutputs(dir, rollbackFile); err != nil {
		return fail(exitRecord, err)
	}
	if parseErr != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		return fail(exitUsage, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	}
	between := slices.Index(programs, "--")
	if *requests == "" || c.Template == "" || *stores == "" || c.OldVersion == "" || between < 1 || between == len(programs)-1 {
		return fail(exitUsage, errors.New("--requests, --db-template, --stores, --old-version and -- <old program> -- <new program> are required\n"+usage))
	}
	c.Old, c.New, c.Stores = programs[:between], programs[between+1:], strings.Split(*stores, ",")
	cmd.TargetVersion = c.TargetVersion
	if err := runrecord.Check(runrecord.Run{
		BotVersion: cmd.BotVersion, Trigger: cmd.Trigger, DataScope: cmd.DataScope, TargetVersion: cmd.TargetVersion,
	}); err != nil {
		return fail(exitUsage, err)
	}
	c.AdminURL, c.RunURL = getenv(adminURLEnv), getenv(runURLEnv)
	if c.AdminURL == "" || c.RunURL == "" {
		return fail(exitUsage, fmt.Errorf("%s and %s are required", adminURLEnv, runURLEnv))
	}
	var err error
	if c.Requests, err = compare.LoadRequests(*requests); err != nil {
		return fail(exitUsage, err)
	}
	if c.Migrations, err = rollback.LoadMigrations(migrations); err != nil {
		return fail(exitUsage, err)
	}

	report, err := r(ctx, c)
	if err != nil {
		return fail(exitUsage, err)
	}
	printRollback(stdout, report)
	for _, e := range report.CleanupErrors {
		printError(stderr, e+". deploycheck db-sweep으로 지움")
	}
	if err := saveRollback(*out, cmd, report); err != nil {
		return fail(exitRecord, err)
	}
	return exitCode(report.Verdict)
}

// saveRollback은 span을 남긴 실행만 rollback.json을 갖게 한다. 응답 값은 span에 넣지 않는다.
func saveRollback(dir string, cmd runrecord.Command, report rollback.Report) error {
	differences := 0
	for _, c := range report.Checks {
		if c.Verdict != run.Pass {
			differences += len(c.Differences)
		}
	}
	cmd.Kind, cmd.ExpectedSource = "rollback", "previous_run"
	cmd.Service, cmd.RuleVersion = report.Service, report.RequestsDigest
	cmd.Verdict, cmd.Reason = report.Verdict, report.Reason
	cmd.StartedAt, cmd.FinishedAt = report.StartedAt, report.FinishedAt
	cmd.Extra = record.Span{
		"bot.deploy_check.old_version":      report.OldVersion,
		"bot.deploy_check.migration_count":  len(report.Migrations),
		"bot.deploy_check.difference_count": differences,
	}
	if len(report.CleanupErrors) > 0 {
		cmd.Extra["bot.deploy_check.cleanup"] = "failed"
	}
	span, err := runrecord.CommandSpan(cmd)
	if err != nil {
		return err
	}
	pending, err := run.PrepareJSON(dir, rollbackFile, report)
	if err != nil {
		return err
	}
	if err := runrecord.Append(filepath.Join(dir, "spans.jsonl"), span); err != nil {
		return errors.Join(err, pending.Discard())
	}
	return pending.Commit()
}

// printRollback은 판정과, 통과하지 못한 요청의 차이만 쓴다. 새 버전이 다르게 답한 필드는 rollback.json에 있다.
func printRollback(w io.Writer, report rollback.Report) {
	_, _ = fmt.Fprintf(w, "verdict: %s%s\n%s\n", report.Verdict, reasonSuffix(report.Reason), rollbackMeanings[report.Verdict])
	if report.Detail != "" {
		printQuoted(w, "", report.Detail)
	}
	for _, s := range report.Stores {
		_, _ = fmt.Fprintf(w, "store %s: %s%s\n", s.Name, s.Verdict, reasonSuffix(s.Reason))
	}
	for _, c := range report.Checks {
		_, _ = fmt.Fprintf(w, "%s %s %s (%s %s): %s%s\n", c.Phase, c.Version, c.Name, c.Method, c.Path, c.Verdict, reasonSuffix(c.Reason))
		if c.Cause != "" {
			_, _ = fmt.Fprintf(w, "  cause: %s\n", c.Cause)
		}
		if c.Verdict == run.Pass {
			continue
		}
		for _, d := range c.Differences {
			printQuoted(w, "  ", fmt.Sprintf("%s %s (%d/%d)", d.Field, d.Part, d.Seen, report.Repeat))
			printQuoted(w, "    ", "old only: "+d.Primary)
			printQuoted(w, "    ", "with new: "+d.Candidate)
		}
	}
}
