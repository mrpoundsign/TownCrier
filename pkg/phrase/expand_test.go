package phrase

import (
	"fmt"
	"slices"
	"testing"
)

func TestExpand(t *testing.T) {
	tests := []struct {
		name    string
		pattern string
		want    []string
	}{
		{"empty", "", nil},
		{"blank", "   ", nil},
		{"plain", "hello", []string{"hello"}},
		{"whitespace normalized", "  (hi,  hello)   nana  ", []string{"hi nana", "hello nana"}},
		{"choice group", "(hi, hello) nana", []string{"hi nana", "hello nana"}},
		{"nested groups", "(a, (b, c)) d", []string{"a d", "b d", "c d"}},
		{"empty choice", "(, hi, hey) nana", []string{"nana", "hi nana", "hey nana"}},
		{"unbalanced open", "(hi nana", []string{"(hi nana"}},
		{"unbalanced close", "hi) nana", []string{"hi) nana"}},
		{"case-insensitive dedupe", "(Hi, hi) there", []string{"Hi there"}},
		{"multiple groups", "(turn, switch) (on, off)", []string{"turn on", "turn off", "switch on", "switch off"}},
		{"nested no-space commas", "(hey,ok (thing,thingy))", []string{"hey", "ok thing", "ok thingy"}},
		{"deep nesting with empty choice", "((hey,ok) (thing(,y)))", []string{"hey thing", "hey thingy", "ok thing", "ok thingy"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := Expand(tc.pattern); !slices.Equal(got, tc.want) {
				t.Fatalf("Expand(%q) = %#v, want %#v", tc.pattern, got, tc.want)
			}
		})
	}

	huge := "(a,b,c,d)(e,f,g,h)(i,j,k,l)(m,n,o,p)(q,r,s,t)"
	if got := Expand(huge); len(got) != MaxExpandedPerPattern {
		t.Fatalf("expected huge pattern capped at %d, got %d", MaxExpandedPerPattern, len(got))
	}
}

func TestExpandList(t *testing.T) {
	if got := ExpandList(nil); got != nil {
		t.Fatalf("ExpandList(nil) = %#v, want nil", got)
	}
	got := ExpandList([]string{"(hi, hello) nana", "HELLO NANA", "other"})
	want := []string{"hi nana", "hello nana", "other"}
	if !slices.Equal(got, want) {
		t.Fatalf("ExpandList() = %#v, want %#v", got, want)
	}

	patterns := make([]string, 0, 10)
	for i := range 10 {
		patterns = append(patterns, fmt.Sprintf("cmd%d (a,b,c,d,e,f,g,h)(i,j,k,l,m,n,o,p)(q,r,s,t,u,v,w,x)", i))
	}
	if got := ExpandList(patterns); len(got) != MaxExpandedTotal {
		t.Fatalf("expected total capped at %d, got %d", MaxExpandedTotal, len(got))
	}
}

func TestSplitTopLevel(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  []string
	}{
		{"empty", "", []string{""}},
		{"no separator", "hey octo", []string{"hey octo"}},
		{"aliases", "octo, hey octo", []string{"octo", " hey octo"}},
		{"groups protected", "octo, (hey, ok) buddy", []string{"octo", " (hey, ok) buddy"}},
		{"nested groups", "(hey,ok (thing,thingy)), other", []string{"(hey,ok (thing,thingy))", " other"}},
		{"unbalanced open", "a, (b, c", []string{"a", " (b, c"}},
		{"unbalanced close", "a), b", []string{"a)", " b"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := SplitTopLevel(tc.input, ','); !slices.Equal(got, tc.want) {
				t.Fatalf("SplitTopLevel(%q) = %#v, want %#v", tc.input, got, tc.want)
			}
		})
	}
}
