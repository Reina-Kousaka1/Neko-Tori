package commands

import (
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"
)

const (
	blackjackHandTTL   = 30 * time.Minute
	blackjackMaxHands  = 256
	blackjackMaxReplay = 4096
)

var errBlackjackDeck = errors.New("unable to prepare a secure blackjack deck")

type blackjackHand struct {
	deck    []uint8
	player  []uint8
	dealer  []uint8
	updated time.Time
}

type blackjackReplay struct {
	action   string
	response string
	updated  time.Time
}

// BlackjackManager owns bounded, process-local no-stakes game sessions. A
// session is deliberately ephemeral and is discarded after inactivity or a
// process restart; no economy or database interface is involved.
type BlackjackManager struct {
	mu      sync.Mutex
	hands   map[string]*blackjackHand
	replays map[string]blackjackReplay
	newDeck func() ([]uint8, error)
	now     func() time.Time
}

func NewBlackjackManager() *BlackjackManager {
	return newBlackjackManager(shuffledBlackjackDeck, time.Now)
}

func newBlackjackManager(deck func() ([]uint8, error), now func() time.Time) *BlackjackManager {
	return &BlackjackManager{hands: make(map[string]*blackjackHand), replays: make(map[string]blackjackReplay), newDeck: deck, now: now}
}

func shuffledBlackjackDeck() ([]uint8, error) {
	deck := make([]uint8, 52)
	for i := range deck {
		deck[i] = uint8(i + 1)
	}
	for i := len(deck) - 1; i > 0; i-- {
		choice, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return nil, errBlackjackDeck
		}
		j := int(choice.Int64())
		deck[i], deck[j] = deck[j], deck[i]
	}
	return deck, nil
}

// Play performs one idempotent blackjack action for one guild member.
func (g *BlackjackManager) Play(guildID, userID, requestID, action string) string {
	if g == nil || g.now == nil || g.newDeck == nil || g.hands == nil || g.replays == nil ||
		!discordUserIDPattern.MatchString(guildID) || !discordUserIDPattern.MatchString(userID) ||
		!discordUserIDPattern.MatchString(requestID) {
		return "I couldn't identify that game request safely. Please try again."
	}
	action = strings.ToLower(strings.TrimSpace(action))
	if action != "deal" && action != "hit" && action != "stand" {
		return "Choose deal, hit, or stand. This game has no Neko Coin stakes."
	}
	key := guildID + "\x00" + userID
	replayKey := key + "\x00" + requestID
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now().UTC()
	g.expire(now)
	if prior, ok := g.replays[replayKey]; ok {
		if prior.action != action {
			return "That request ID was already used for a different blackjack action."
		}
		return prior.response
	}
	if len(g.replays) >= blackjackMaxReplay {
		return "The table is briefly busy. Please try again in a moment."
	}
	response := g.playLocked(key, action, now)
	g.recordReplay(replayKey, blackjackReplay{action: action, response: response, updated: now})
	return response
}

func (g *BlackjackManager) playLocked(key, action string, now time.Time) string {
	hand := g.hands[key]
	switch action {
	case "deal":
		if hand != nil {
			return "You already have a hand in progress. Choose hit or stand."
		}
		if len(g.hands) >= blackjackMaxHands {
			return "The table is full right now. Please try again later."
		}
		deck, err := g.newDeck()
		if err != nil || !validBlackjackDeck(deck) {
			return "The deck could not be prepared safely. Please try again later."
		}
		hand = &blackjackHand{deck: deck, updated: now}
		for i := 0; i < 2; i++ {
			hand.player = append(hand.player, drawBlackjackCard(hand))
			hand.dealer = append(hand.dealer, drawBlackjackCard(hand))
		}
		playerScore, dealerScore := blackjackScore(hand.player), blackjackScore(hand.dealer)
		if playerScore == 21 || dealerScore == 21 {
			delete(g.hands, key)
			return blackjackResult(hand, playerScore, dealerScore)
		}
		g.hands[key] = hand
		return fmt.Sprintf("Your hand: %s (%d). Dealer shows: %s. Choose hit or stand.",
			formatBlackjackCards(hand.player), playerScore, formatBlackjackCard(hand.dealer[0]))
	case "hit":
		if hand == nil {
			return "There is no active hand. Start one with deal."
		}
		hand.player = append(hand.player, drawBlackjackCard(hand))
		hand.updated = now
		score := blackjackScore(hand.player)
		if score > 21 {
			delete(g.hands, key)
			return fmt.Sprintf("Bust — your hand was %s (%d). No coins were wagered.", formatBlackjackCards(hand.player), score)
		}
		return fmt.Sprintf("Your hand: %s (%d). Dealer shows: %s. Choose hit or stand.",
			formatBlackjackCards(hand.player), score, formatBlackjackCard(hand.dealer[0]))
	case "stand":
		if hand == nil {
			return "There is no active hand. Start one with deal."
		}
		for blackjackScore(hand.dealer) < 17 {
			hand.dealer = append(hand.dealer, drawBlackjackCard(hand))
		}
		playerScore, dealerScore := blackjackScore(hand.player), blackjackScore(hand.dealer)
		delete(g.hands, key)
		return blackjackResult(hand, playerScore, dealerScore)
	default:
		return "Choose deal, hit, or stand. This game has no Neko Coin stakes."
	}
}

func (g *BlackjackManager) expire(now time.Time) {
	for key, hand := range g.hands {
		if now.Sub(hand.updated) >= blackjackHandTTL {
			delete(g.hands, key)
		}
	}
	for key, replay := range g.replays {
		if now.Sub(replay.updated) >= blackjackHandTTL {
			delete(g.replays, key)
		}
	}
}

func (g *BlackjackManager) recordReplay(key string, replay blackjackReplay) {
	g.replays[key] = replay
}

func drawBlackjackCard(hand *blackjackHand) uint8 {
	card := hand.deck[0]
	hand.deck = hand.deck[1:]
	return card
}

func validBlackjackDeck(deck []uint8) bool {
	if len(deck) != 52 {
		return false
	}
	seen := [53]bool{}
	for _, card := range deck {
		if card < 1 || card > 52 || seen[card] {
			return false
		}
		seen[card] = true
	}
	return true
}

func blackjackScore(cards []uint8) int {
	total, aces := 0, 0
	for _, card := range cards {
		rank := int((card-1)%13) + 1
		switch {
		case rank == 1:
			total += 11
			aces++
		case rank >= 10:
			total += 10
		default:
			total += rank
		}
	}
	for total > 21 && aces > 0 {
		total -= 10
		aces--
	}
	return total
}

func formatBlackjackCard(card uint8) string {
	rank := int((card-1)%13) + 1
	suits := [...]string{"♣", "♦", "♥", "♠"}
	labels := [...]string{"", "A", "2", "3", "4", "5", "6", "7", "8", "9", "10", "J", "Q", "K"}
	return labels[rank] + suits[(card-1)/13]
}

func formatBlackjackCards(cards []uint8) string {
	labels := make([]string, len(cards))
	for index, card := range cards {
		labels[index] = formatBlackjackCard(card)
	}
	return strings.Join(labels, ", ")
}

func blackjackResult(hand *blackjackHand, playerScore, dealerScore int) string {
	playerCards, dealerCards := formatBlackjackCards(hand.player), formatBlackjackCards(hand.dealer)
	switch {
	case playerScore > 21:
		return fmt.Sprintf("Bust — your hand was %s (%d); dealer had %s (%d). No coins were wagered.", playerCards, playerScore, dealerCards, dealerScore)
	case dealerScore > 21:
		return fmt.Sprintf("Dealer busts with %s (%d). Your hand: %s (%d). You win this no-stakes round!", dealerCards, dealerScore, playerCards, playerScore)
	case playerScore == 21 && len(hand.player) == 2 && dealerScore != 21:
		return fmt.Sprintf("Natural blackjack! Your hand: %s (%d); dealer: %s (%d). You win this no-stakes round!", playerCards, playerScore, dealerCards, dealerScore)
	case playerScore > dealerScore:
		return fmt.Sprintf("You win this no-stakes round! Your hand: %s (%d); dealer: %s (%d).", playerCards, playerScore, dealerCards, dealerScore)
	case playerScore < dealerScore:
		return fmt.Sprintf("Dealer wins this no-stakes round. Your hand: %s (%d); dealer: %s (%d).", playerCards, playerScore, dealerCards, dealerScore)
	default:
		return fmt.Sprintf("A tie! Your hand: %s (%d); dealer: %s (%d). No coins were wagered.", playerCards, playerScore, dealerCards, dealerScore)
	}
}

func blackjackDeckWithTop(cards ...uint8) func() ([]uint8, error) {
	return func() ([]uint8, error) {
		seen := [53]bool{}
		deck := append([]uint8(nil), cards...)
		for _, card := range deck {
			if card < 1 || card > 52 || seen[card] {
				return nil, errBlackjackDeck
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
