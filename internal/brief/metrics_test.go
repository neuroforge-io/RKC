package brief

import (
	"strings"
	"testing"
)

func TestMetricExact(t *testing.T) {
	for _, tc := range []struct{ raw, pointer, want string }{
		{" \n -0.012300E+2 \t", "", "-0.012300E+2"},
		{`{"rows":[{"a/b":{"~":1}},{"a/b":{"~":9007199254740993}}]}`, "/rows/1/a~1b/~0", "9007199254740993"},
		{`{"~1":{"":1.000,"/":2}}`, "/~01/", "1.000"},
		{`{"~1":{"":1.000,"/":2}}`, "/~01/~1", "2"},
		{`{"01":{"Ω":[null,true,false,0,"0"]}}`, "/01/Ω/3", "0"},
		{`{"a%20b":-0,"a b":1}`, "/a%20b", "-0"},
		{`[[],[42],{}]`, "/1/0", "42"},
		{strings.Repeat("[", maxMetricDepth) + "5" + strings.Repeat("]", maxMetricDepth), strings.Repeat("/0", maxMetricDepth), "5"},
	} {
		got, err := Metric([]byte(tc.raw), tc.pointer)
		if err != nil || got != tc.want {
			t.Errorf("Metric(%q, %q) = %q, %v, want %q", tc.raw, tc.pointer, got, err, tc.want)
		}
	}
}

func TestMetricRejectsMalformedReceipts(t *testing.T) {
	for _, raw := range []string{
		"", "true", "NaN", "Infinity", "1e+", `{"n":-Infinity}`, `{"n":01}`,
		`{"n":1,"n":2}`, `{"n":1,"x":[{"a":true,"\u0061":false}]}`,
		`{"n":1}{}`, `{"n":1} trailing`, `{"n":1]`, `{"n":1,`, `{"n":1,}`,
		`{"n":1,"x":[}`, `{"n":1,"x":[0,]}`, `{"n":1,"x":`,
		`{"n":null}`, `{"n":"7"}`, `{"n":[]}`, `{"n":{}}`, `{"n":true}`,
		"{\"n\":1,\"x\":\"\xff\"}",
		`{"n":1,"x":` + strings.Repeat("[", maxMetricDepth) + "0" + strings.Repeat("]", maxMetricDepth) + "}",
	} {
		if got, err := Metric([]byte(raw), "/n"); err == nil || got != "" {
			t.Errorf("expected rejection of %q, got %q, %v", raw, got, err)
		}
	}
}

func TestMetricRejectsBadPointers(t *testing.T) {
	const raw = `{"rows":[5,6],"~2":7,"~":8}`
	for _, pointer := range []string{
		"", "rows/0", "#/rows/0", "/rows", "/Rows/0", "/rows/01", "/rows/2",
		"/rows/-", "/rows/-1", "/rows/+0", "/rows/ 1", "/rows/1/", "/rows/",
		"/~", "/~2", "/~~0", "/\xff", strings.Repeat("/0", maxMetricDepth+1),
	} {
		if got, err := Metric([]byte(raw), pointer); err == nil || got != "" {
			t.Errorf("expected rejection of %q, got %q, %v", pointer, got, err)
		}
	}
}

func TestPercentExact(t *testing.T) {
	for _, tc := range []struct {
		part, total string
		decimals    int
		want        string
	}{
		{"0", "1", 0, "0%"},
		{"7", "7", 2, "100.00%"},
		{"1", "8", 0, "13%"},
		{"1", "32", 2, "3.13%"},
		{"17", "23", 2, "73.91%"},
		{"19", "25", 1, "76.0%"},
		{"2", "3", 6, "66.666667%"},
		{"999999999999999999999999", "200000000000000000000000000", 0, "0%"},
		{"1000000000000000000000000", "200000000000000000000000000", 0, "1%"},
	} {
		got, err := Percent(tc.part, tc.total, tc.decimals)
		if err != nil || got != tc.want {
			t.Errorf("Percent(%q, %q, %d) = %q, %v, want %q", tc.part, tc.total, tc.decimals, got, err, tc.want)
		}
	}
}

func TestPercentRejectsInvalidCounts(t *testing.T) {
	for _, tc := range []struct {
		part, total string
		decimals    int
	}{
		{"0", "0", 2}, {"3", "2", 2}, {"-1", "2", 2}, {"-0", "2", 2},
		{"0", "-1", 2}, {"2", "02", 2}, {"1.0", "2", 2}, {"+1", "2", 2},
		{"", "2", 2}, {"0", "1e2", 2}, {" 1", "2", 2}, {"0", "1", 7},
		{"0", "1", -1}, {"1", strings.Repeat("1", 1025), 2},
	} {
		if got, err := Percent(tc.part, tc.total, tc.decimals); err == nil || got != "" {
			t.Errorf("expected rejection of %+v, got %q, %v", tc, got, err)
		}
	}
}

func TestCountCollections(t *testing.T) {
	data := []byte(`{"rows":[null,{"x":"s","y":true},[]],"n":2}`)
	for ptr, want := range map[string]string{"": "2", "/rows": "3", "/rows/1": "2", "/rows/2": "0"} {
		if got, err := Count(data, ptr); err != nil || got != want {
			t.Fatalf("count %q = %q %v", ptr, got, err)
		}
	}
	for _, ptr := range []string{"/n", "/rows/0", "/rows/1/x", "/rows/01", "/missing"} {
		if _, err := Count(data, ptr); err == nil {
			t.Fatal("unexpected count", ptr)
		}
	}
	if _, err := Count([]byte(`{"r":[],"r":[]}`), "/r"); err == nil {
		t.Fatal("duplicate key")
	}
}
