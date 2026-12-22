package shared

import "testing"

func TestSnapshotChecksRefuseUnusableFiles(t *testing.T) {
	for _, testCase := range []struct {
		label string
		check func([]byte) error
		good  string
		bad   []string
	}{
		{"ranking", checkRankingSnapshot, "rank,id,name,openrouter_id,hf_id\n1,a,A,a,a\n", []string{"", "rank,id\n1,a\n", "rank,id,name,openrouter_id,hf_id\n"}},
		{"prices", checkPriceSnapshot, `{"data":[{"pricing":{"prompt":"0.1"}}]}`, []string{"<html>", `{"data":[]}`}},
		{"rates", checkRateSnapshot, `<E><Cube><Cube time="2026-12-21"><Cube currency="USD" rate="1"/></Cube></Cube></E>`, []string{"text", "<E><Cube></Cube></E>"}},
	} {
		if err := testCase.check([]byte(testCase.good)); err != nil {
			t.Errorf("%s: good file refused: %v", testCase.label, err)
		}
		for _, body := range testCase.bad {
			if testCase.check([]byte(body)) == nil {
				t.Errorf("%s: accepted %q", testCase.label, body)
			}
		}
	}
}
