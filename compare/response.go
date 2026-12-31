package compare

import (
	"context"
	"net/http"
	"strconv"
)

// Response는 응답 하나에서 읽은 사실이다.
type Response struct{ facts facts }

// Status는 응답의 상태 코드다.
func (r Response) Status() int {
	code, _ := strconv.Atoi(r.facts.get("status").value) // factsOf가 넣은 숫자
	return code
}

// NewClient는 대상에 직접 연결하는 클라이언트다.
func NewClient() *http.Client {
	return &http.Client{
		// 프록시를 거치지 않고, 다른 곳의 응답을 대상의 응답으로 비교하지 않게 리다이렉트를 따라가지 않는다.
		Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Send는 요청 하나를 target에 보낸다. 오류의 뜻은 Failure가 정한다.
func Send(ctx context.Context, client *http.Client, target string, r Request) (Response, error) {
	f, err := send(ctx, client, target, r)
	return Response{f}, err
}

// Round는 같은 요청 한 번에 대한 세 응답이다.
type Round struct{ Primary, Secondary, Candidate Response }

// Judge는 Run과 같은 규칙으로 요청 하나를 비교한다.
func Judge(r Request, rounds []Round) RequestResult {
	t := newTally()
	for _, x := range rounds {
		t.add(x.Primary.facts, x.Secondary.facts, x.Candidate.facts)
	}
	return result(r, t, nil)
}

// Failure는 Send의 오류로 끝난 요청의 판정이다.
func Failure(r Request, err error) RequestResult { return result(r, newTally(), err) }
