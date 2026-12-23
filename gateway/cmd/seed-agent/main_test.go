package main

import (
	"slices"
	"testing"
)

func TestGrantList(t *testing.T) {
	got, err := grantList(" search_documents, ,reset_password,search_documents ")
	if err != nil || !slices.Equal(got, []string{"search_documents", "reset_password"}) {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range []string{"Search", "reset-password", "a b", "x;rm"} {
		if _, err := grantList(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestTenantPattern(t *testing.T) {
	for _, ok := range []string{"acme", "org_2abcDEF", "a-b"} {
		if !tenantPattern.MatchString(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", "-acme", "acme corp", "acme;", "<tenant>"} {
		if tenantPattern.MatchString(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}
