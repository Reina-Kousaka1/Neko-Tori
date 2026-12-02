package commands

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func blackjackDeckWithTop(cards ...uint8) func() ([]uint8, error) {
	return func() ([]uint8, error) {
		seen := [53]bool{}
		deck := append([]uint8(nil), cards...)
		for _, card := range deck {
			if card < 1 || card > 52 || seen[card] {
				return nil, errors.New("invalid test deck")
			}
			seen[card] = true
		}
		for card := uint8(1); card <= 52; card++ {
			if !seen[card] {
				deck = append(deck, card)
			}
		}
		return deck, nil
	}
}

func TestBlackjackNoStakesRoundsAndGuildIsolation(t *testing.T) {
	manager := newBlackjackManager(blackjackDeckWithTop(10, 2, 7, 3, 12, 8), time.Now)
	deal := manager.Play("100", "200", "300", "deal")
	if !strings.Contains(deal, "17") || !strings.Contains(deal, "Dealer shows") {
		t.Fatalf("deal response = %q", deal)
	}
	if repeated := manager.Play("100", "200", "300", "deal"); repeated != deal {
		t.Fatalf("duplicate interaction response=%q, want %q", repeated, deal)
	}
	if conflict := manager.Play("100", "200", "300", "hit"); !strings.Contains(conflict, "different blackjack action") {
		t.Fatalf("request ID conflict response = %q", conflict)
	}
	if otherGuild := manager.Play("101", "200", "301", "stand"); !strings.Contains(otherGuild, "no active hand") {
		t.Fatalf("guild isolation response = %q", otherGuild)
	}
	result := manager.Play("100", "200", "302", "stand")
	if !strings.Contains(result, "Dealer busts") || !strings.Contains(result, "no-stakes round") {
		t.Fatalf("stand response = %q", result)
	}
	if got := manager.Play("100", "200", "303", "hit"); !strings.Contains(got, "no active hand") {
		t.Fatalf("finished hand remained active: %q", got)
	}
}

func TestBlackjackBustNaturalAndBadDeck(t *testing.T) {
	bust := newBlackjackManager(blackjackDeckWithTop(10, 2, 9, 3, 5), time.Now)
	if got := bust.Play("100", "200", "300", "deal"); !strings.Contains(got, "19") {
		t.Fatalf("deal = %q", got)
	}
	if got := bust.Play("100", "200", "301", "hit"); !strings.Contains(got, "Bust") || !strings.Contains(got, "No coins") {
		t.Fatalf("bust = %q", got)
	}

	natural := newBlackjackManager(blackjackDeckWithTop(1, 2, 10, 3), time.Now)
	if got := natural.Play("100", "200", "302", "deal"); !strings.Contains(got, "Natural blackjack") {
		t.Fatalf("natural = %q", got)
	}

	bad := newBlackjackManager(func() ([]uint8, error) { return make([]uint8, 52), nil }, time.Now)
	if got := bad.Play("100", "200", "303", "deal"); !strings.Contains(got, "could not be prepared safely") {
		t.Fatalf("invalid deck accepted: %q", got)
	}
}

func TestBlackjackConcurrentDuplicateAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	manager := newBlackjackManager(blackjackDeckWithTop(10, 2, 9, 3), func() time.Time { return now })
	const callers = 24
	responses := make([]string, callers)
	var wg sync.WaitGroup
	for i := range responses {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			responses[index] = manager.Play("100", "200", "300", "deal")
		}(i)
	}
	wg.Wait()
	for _, response := range responses[1:] {
		if response != responses[0] {
			t.Fatalf("concurrent duplicate responses differ: %q != %q", response, responses[0])
		}
	}
	now = now.Add(blackjackHandTTL)
	if got := manager.Play("100", "200", "301", "hit"); !strings.Contains(got, "no active hand") {
		t.Fatalf("expired hand remained active: %q", got)
	}
}

func TestBlackjackRegisteredForSlashPrefixAndMention(t *testing.T) {
	registry, err := DefaultRegistry(healthStub{})
	if err != nil {
		t.Fatal(err)
	}
	definition, ok := registry.Definition("blackjack")
	if !ok || definition.Handler == nil || len(definition.Options) != 1 || definition.Options[0].Name != "action" ||
		len(definition.Options[0].Choices) != 3 || helpCategoryFor("blackjack") != "games" {
		t.Fatalf("blackjack registration = %+v, exists=%v", definition, ok)
	}
	ctx := WithInvocation(context.Background(), Invocation{GuildID: "100", UserID: "200", RequestID: "300"})
	if response, found, err := registry.Execute(ctx, "blackjack", []string{"deal", "unexpected"}); err != nil || !found ||
		response != "Choose deal, hit, or stand. This game has no Neko Coin stakes." {
		t.Fatalf("slash-style execution response=%q found=%v err=%v", response, found, err)
	}
	name, args, matched := ParsePrefix("nya!blackjack hit", "900")
	if !matched || name != "blackjack" || len(args) != 1 || args[0] != "hit" {
		t.Fatalf("prefix parse = %q %v %v", name, args, matched)
	}
	name, args, matched = ParsePrefix("<@!900> blackjack stand", "900")
	if !matched || name != "blackjack" || len(args) != 1 || args[0] != "stand" {
		t.Fatalf("mention parse = %q %v %v", name, args, matched)
	}
}

func TestBlackjackScoreHandlesSoftAces(t *testing.T) {
	if score := blackjackScore([]uint8{1, 10}); score != 21 {
		t.Fatalf("soft 21 score = %d", score)
	}
	if score := blackjackScore([]uint8{1, 10, 9}); score != 20 {
		t.Fatalf("ace adjustment score = %d", score)
	}
}
