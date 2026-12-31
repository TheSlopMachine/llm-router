package luaplugin

import "testing"

func TestNormalizeLegacyID(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"TheSlopMachine/Z.ai", "theslopmachine/z-ai"},
		{"TheSlopMachine/Monosans-Proxy-List", "theslopmachine/monosans-proxy-list"},
		{"llm-router/OpenRouter", "llm-router/openrouter"},
		{"theslopmachine/cerebras", "theslopmachine/cerebras"},
		{"manual/TheSlopMachine/Z.ai", "theslopmachine/z-ai"},
		{"github/TheSlopMachine/llm-router-store/TheSlopMachine/cerebras", "theslopmachine/cerebras"},
		{"index/https-raw-githubusercontent-com-80dc9c77/TheSlopMachine/Cerebras", "theslopmachine/cerebras"},
		{"no-slash", ""},
		{"", ""},
		{"Owner/", ""},
		{"/Name", ""},
		{"manual/Author/", ""},
		{"Owner/!!!", ""},
	}
	for _, tc := range cases {
		if got := NormalizeLegacyID(tc.input); got != tc.want {
			t.Errorf("NormalizeLegacyID(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}
