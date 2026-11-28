package commands

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type healthStub struct{ err error }

func (s healthStub) Health(context.Context) error { return s.err }

func TestPrefixAndMentionUseSharedCommandNames(t *testing.T) {
	tests := []struct {
		content string
		name    string
		args    []string
		matched bool
	}{
		{"j!ping", "ping", nil, true},
		{" j!db-health now ", "db-health", []string{"now"}, true},
		{"<@123> ping", "ping", nil, true},
		{"<@!123> DB-HEALTH", "db-health", nil, true},
		{"<@124> ping", "", nil, false},
		{"unrelated", "", nil, false},
		{"j!", "", nil, false},
	}
	for _, test := range tests {
		name, args, matched := ParsePrefix(test.content, "123")
		if name != test.name || !reflect.DeepEqual(args, test.args) || matched != test.matched {
			t.Errorf("ParsePrefix(%q)=(%q,%v,%v)", test.content, name, args, matched)
		}
	}
}

func TestDefaultCommandsHandleDatabaseSuccessAndFailureSafely(t *testing.T) {
	registry, err := DefaultRegistry(healthStub{})
	if err != nil {
		t.Fatal(err)
	}
	response, found, err := registry.Execute(context.Background(), "db-health", nil)
	if err != nil || !found || response != "NekoDB is reachable and authenticated." {
		t.Fatalf("healthy response=%q found=%v err=%v", response, found, err)
	}
	registry, err = DefaultRegistry(healthStub{err: errors.New("synthetic transport failure")})
	if err != nil {
		t.Fatal(err)
	}
	response, found, err = registry.Execute(context.Background(), "db-health", nil)
	if err != nil || !found || response != "NekoDB is unavailable right now." {
		t.Fatalf("failure response=%q found=%v err=%v", response, found, err)
	}
	response, found, err = registry.Execute(context.Background(), "ping", nil)
	if err != nil || !found || response == "" {
		t.Fatalf("ping response=%q found=%v err=%v", response, found, err)
	}
	if _, found, err := registry.Execute(context.Background(), "unknown", nil); err != nil || found {
		t.Fatalf("unknown command found=%v err=%v", found, err)
	}
}

func TestRegistryRejectsDuplicateDefinitions(t *testing.T) {
	registry := NewRegistry()
	definition := Definition{Name: "ping", Description: "health", Handler: func(context.Context, []string) (string, error) { return "ok", nil }}
	if err := registry.Register(definition); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(definition); !errors.Is(err, ErrInvalidCommand) {
		t.Fatalf("duplicate registration error=%v", err)
	}
}
