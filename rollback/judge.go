package rollback

import (
	"fmt"
	"net/http"
	"slices"

	"github.com/ai-workkit/deploy-check/compare"
	"github.com/ai-workkit/deploy-check/run"
)

func reads(r compare.Request) bool { return r.Method == http.MethodGet || r.Method == http.MethodHead }

// outcome은 응답 전체의 판정이다.
type outcome struct {
	checks  []Check
	verdict run.Verdict
	reason  run.Reason
	detail  string
}

// judge는 대조 실행 둘과 실제 실행의 응답을 판정한다. 깨진 증거가 하나라도 있으면 fail이고,
// 없으면 확인하지 못한 것이 하나라도 있을 때 undecidable이다.
func judge(requests []compare.Request, primary, secondary, actual trace) outcome {
	o := outcome{checks: []Check{}, verdict: run.Undecidable}
	for i, control := range []trace{primary, secondary} {
		if h := control.halt; h != nil {
			o.reason, o.detail = h.reason, fmt.Sprintf("대조 실행 %d: %s", i+1, h.detail)
			return o
		}
	}
	wrote := false
	for _, phase := range []Phase{Seed, Mixed, Restore} {
		for i, req := range requests {
			compared := func(version slot) compare.RequestResult {
				k := key{phase, version, i}
				return judgeRequest(req, primary.responses[k], secondary.responses[k], actual.responses[k])
			}
			var fresh compare.RequestResult
			if got := actual.responses[key{phase, newSlot, i}]; len(got) > 0 {
				fresh = compared(newSlot)
				wrote = wrote || !reads(req) && slices.ContainsFunc(got, succeeded)
				o.checks = append(o.checks, Check{phase, newSlot, judgeNew(fresh)})
			}
			if len(actual.responses[key{phase, oldSlot, i}]) == 0 {
				continue
			}
			res := compared(oldSlot)
			if res.Verdict == run.Fail {
				if phase == Seed {
					// 아직 아무것도 바꾸지 않았는데 다르면 요청이 재현되지 않는 것이다. 뒤 단계의 차이도 믿을 수 없다.
					res.Verdict, res.Reason = run.Undecidable, run.BaselineNoisy
					o.checks, o.reason = append(o.checks, Check{phase, oldSlot, res}), res.Reason
					return o
				} else if !broken(res, fresh, phase == Mixed && reads(req)) {
					res.Verdict, res.Reason = run.Undecidable, run.DataChanged
				}
			}
			o.checks = append(o.checks, Check{phase, oldSlot, res})
		}
	}
	failed := false
	if h := actual.halt; h != nil {
		failed, o.detail = h.broken, h.detail
		if h.check != nil {
			o.checks = append(o.checks, *h.check)
		} else {
			o.reason = h.reason
		}
	}
	for _, c := range o.checks {
		failed = failed || c.Verdict == run.Fail
		if c.Verdict == run.Undecidable && o.reason == "" {
			o.reason = c.Reason
		}
	}
	switch {
	case failed:
		o.verdict, o.reason = run.Fail, ""
	case o.reason != "":
	case !wrote:
		o.reason = run.NoNewData
	default:
		o.verdict = run.Pass
	}
	return o
}

// judgeRequest는 실제 실행이 받은 응답까지만 대조 실행과 견준다. 실제 실행은 중간에 멈췄을 수 있다.
func judgeRequest(req compare.Request, primary, secondary, actual []compare.Response) compare.RequestResult {
	rounds := make([]compare.Round, len(actual))
	unhealthy := false
	for n := range actual {
		rounds[n] = compare.Round{Primary: primary[n], Secondary: secondary[n], Candidate: actual[n]}
		unhealthy = unhealthy || primary[n].Status() >= 500
	}
	res := compare.Judge(req, rounds)
	if unhealthy {
		// 옛 버전끼리도 실패하는 요청은 응답이 같아도 되돌릴 수 있다는 근거가 아니다.
		res.Verdict, res.Reason = run.Undecidable, run.BaselineNoisy
	}
	return res
}

func succeeded(r compare.Response) bool { return r.Status() >= 200 && r.Status() < 300 }

// judgeNew는 새 버전의 응답을 상태 코드로만 본다. 새 버전은 다른 내용으로 답할 수 있지만,
// 옛 버전이 처리하던 요청을 처리하지 못했으면 확인할 새 값도 없다.
func judgeNew(res compare.RequestResult) compare.RequestResult {
	changed := slices.ContainsFunc(res.Differences, func(d compare.Difference) bool { return d.Field == "status" })
	switch {
	case changed:
		res.Verdict, res.Reason = run.Undecidable, run.NewVersionError
	case res.Verdict == run.Fail || res.Reason == run.NoComparable:
		res.Verdict, res.Reason = run.Pass, ""
	}
	return res
}

// broken은 옛 버전의 응답 차이가 옛 버전의 잘못인지 본다. 상태 코드가 달라졌으면 잘못이다.
// 본문만 다르면 같은 DB를 같은 때 읽은 새 버전이 대조 실행과 같게 답한 필드일 때만 잘못이다.
// 새 버전도 다르게 답했으면 값이 바뀐 것인지 옛 버전이 잘못 읽은 것인지 알 수 없다.
func broken(old, fresh compare.RequestResult, sameState bool) bool {
	return slices.ContainsFunc(old.Differences, func(d compare.Difference) bool {
		if d.Field == "status" {
			return true
		}
		return sameState && fresh.Compared > 0 &&
			!slices.ContainsFunc(fresh.Differences, func(f compare.Difference) bool { return f.Field == d.Field }) &&
			!slices.Contains(fresh.Noise, d.Field+" type") && !slices.Contains(fresh.Noise, d.Field+" value")
	})
}
