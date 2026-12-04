package commands

import (
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/catalog"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/community"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/persona"
	nekodbv1 "github.com/Reina-Kousaka1/NekoDB/protocol/v1"
)

var commandNamePattern = regexp.MustCompile(`^[\p{Ll}0-9][\p{Ll}0-9_-]{0,31}$`)
var discordUserIDPattern = regexp.MustCompile(`^[0-9]{1,20}$`)
var catalogIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)
var catalogLabelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _.'!?+-]{0,63}$`)
var wardrobeSlotPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,15}$`)
var presetNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,23}$`)
var marketListingIDPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
var marketCursorPattern = regexp.MustCompile(`^[0-9]{1,13}:[a-f0-9]{64}$`)

var ErrSuggestionCooldown = errors.New("suggestion cooldown is active")

func validMarketID(value string) bool     { return marketListingIDPattern.MatchString(value) }
func validMarketCursor(value string) bool { return marketCursorPattern.MatchString(value) }
func validDividendDay(value string) bool {
	day, err := time.Parse("2006-01-02", value)
	return err == nil && day.Format("2006-01-02") == value
}

func secureChoice(count int) (int, error) {
	if count <= 0 {
		return 0, ErrInvalidCommand
	}
	value, err := cryptorand.Int(cryptorand.Reader, big.NewInt(int64(count)))
	if err != nil {
		return 0, err
	}
	return int(value.Int64()), nil
}

var dailyQuestions = [...]string{
	"Which small thing can turn an ordinary day around for you?",
	"If you could learn one skill overnight, what would you choose?",
	"What fictional place would you visit for one afternoon?",
	"Which song always improves your mood?",
	"What is a food combination you will defend forever?",
	"If your week had a title, what would it be?",
	"What is something you would like to try this year?",
	"Which animal would make the most chaotic roommate?",
	"What is your favorite way to spend a quiet evening?",
	"If you could keep one mythical creature as a tiny companion, what would it be?",
}

type triviaQuestion struct {
	prompt  string
	choices [4]string
	answer  int
}

var dailyTriviaQuestions = [...]triviaQuestion{
	{prompt: "Which planet is home to Olympus Mons, the largest known volcano in the Solar System?", choices: [4]string{"Venus", "Mars", "Jupiter", "Mercury"}, answer: 1},
	{prompt: "Which sea animal has three hearts?", choices: [4]string{"Dolphin", "Shark", "Octopus", "Sea turtle"}, answer: 2},
	{prompt: "What is the chemical symbol for gold?", choices: [4]string{"Ag", "Gd", "Go", "Au"}, answer: 3},
	{prompt: "Which continent contains the Sahara Desert?", choices: [4]string{"Africa", "Asia", "South America", "Australia"}, answer: 0},
	{prompt: "What is the fastest land animal?", choices: [4]string{"Cheetah", "Lion", "Pronghorn", "Greyhound"}, answer: 0},
	{prompt: "How many sides does a hexagon have?", choices: [4]string{"Five", "Six", "Seven", "Eight"}, answer: 1},
	{prompt: "Which instrument has strings, keys, and pedals?", choices: [4]string{"Harp", "Organ", "Piano", "Accordion"}, answer: 2},
	{prompt: "Which gas do plants absorb from the atmosphere during photosynthesis?", choices: [4]string{"Oxygen", "Nitrogen", "Hydrogen", "Carbon dioxide"}, answer: 3},
	{prompt: "What is the capital of Japan?", choices: [4]string{"Kyoto", "Osaka", "Tokyo", "Sapporo"}, answer: 2},
	{prompt: "Which planet is best known for its prominent ring system?", choices: [4]string{"Neptune", "Saturn", "Uranus", "Mars"}, answer: 1},
}

func questionForUTCDate(date time.Time) string {
	day := date.UTC().Unix() / int64(24*time.Hour/time.Second)
	index := day % int64(len(dailyQuestions))
	if index < 0 {
		index += int64(len(dailyQuestions))
	}
	return dailyQuestions[index]
}

func triviaForUTCDate(date time.Time) triviaQuestion {
	day := date.UTC().Unix() / int64(24*time.Hour/time.Second)
	index := day % int64(len(dailyTriviaQuestions))
	if index < 0 {
		index += int64(len(dailyTriviaQuestions))
	}
	return dailyTriviaQuestions[index]
}

func renderTriviaQuestion(question triviaQuestion) EmbedResponse {
	var description strings.Builder
	description.WriteString(question.prompt)
	for index, choice := range question.choices {
		fmt.Fprintf(&description, "\n%c. %s", 'A'+rune(index), choice)
	}
	description.WriteString("\n\nNo Neko Coins are involved. The question changes at 00:00 UTC.")
	return EmbedResponse{Title: "Daily Trivia", Description: description.String(), Color: 0x7B4B94}
}

func parseTriviaAnswer(value string) (int, bool) {
	if len(value) != 1 {
		return 0, false
	}
	switch strings.ToUpper(value) {
	case "A":
		return 0, true
	case "B":
		return 1, true
	case "C":
		return 2, true
	case "D":
		return 3, true
	default:
		return 0, false
	}
}

func positiveMarketInteger(value string, maximum int64) (int64, error) {
	if value == "" || len(value) > 19 {
		return 0, ErrInvalidCommand
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil || parsed <= 0 || maximum > 0 && parsed > maximum {
		return 0, ErrInvalidCommand
	}
	return parsed, nil
}

func marketplaceFailure(err error) string {
	var remote interface{ ErrorCode() string }
	if errors.As(err, &remote) {
		switch remote.ErrorCode() {
		case "INSUFFICIENT_FUNDS":
			return "Your wallet does not have enough Neko Coins for that listing."
		case "ITEM_NOT_OWNED":
			return "You do not own enough of that configured boutique item to list it."
		case "ITEM_EQUIPPED":
			return "Unequip the item first; listing it would leave your wardrobe without its equipped copy."
		case "MARKET_LISTING_NOT_FOUND":
			return "That listing is no longer available in this server."
		case "MARKET_OWN_LISTING":
			return "You cannot buy your own listing."
		case "MARKET_QUANTITY_UNAVAILABLE":
			return "That listing does not have the requested quantity remaining."
		case "MARKET_LIMIT_REACHED":
			return "This server has reached its active listing limit."
		case "LIMIT_REACHED":
			return "The transaction reached a configured storage or balance limit."
		case "IDEMPOTENCY_CONFLICT":
			return "This interaction ID was already used for a different marketplace request. Nothing was repeated."
		case "TRANSACTION_CONFLICT":
			return "A wallet or listing changed at the same time. Please submit a new request."
		case "COMMIT_UNKNOWN":
			return "NekoDB could not confirm the result. Please do not repeat this action until the wallet and listing are checked."
		}
	}
	if isTransactionConflict(err) {
		return "A wallet or listing changed at the same time. Please submit a new request."
	}
	return "I couldn't complete that marketplace action right now."
}

func stockMarketFailure(err error) string {
	var remote interface{ ErrorCode() string }
	if errors.As(err, &remote) {
		switch remote.ErrorCode() {
		case "NOT_FOUND", "DISABLED":
			return "The virtual stock market is not configured or enabled for this server. Ask a server administrator to check the NekoDB command configuration."
		case "INSUFFICIENT_FUNDS":
			return "Your Neko Coins balance is too low for that trade."
		case "INSUFFICIENT_SHARES":
			return "You don't own enough shares for that sale. Nice try, though."
		case "IDEMPOTENCY_CONFLICT":
			return "That request ID was already used for a different trade; nothing was repeated."
		case "TRANSACTION_CONFLICT":
			return "Your portfolio changed at the same time. Please submit a fresh request."
		case "COMMIT_UNKNOWN":
			return "NekoDB couldn't confirm the trade result. Please check your balance and portfolio before trying again."
		case "DIVIDEND_ALREADY_CLAIMED":
			return "Today's portfolio dividend has already been claimed. Come back after the next UTC day."
		case "NO_DIVIDEND":
			return "Your current portfolio has no configured dividend payout today."
		}
	}
	if isTransactionConflict(err) {
		return "Your portfolio changed at the same time. Please submit a fresh request."
	}
	return "I couldn't reach the Royal Exchange just now. No trade success is assumed."
}

func registerStockMarketCommands(registry *Registry, database StockMarketDatabase) error {
	if err := registry.Register(Definition{Name: "börse", Description: "Check this server's virtual Neko Coins stock market.", Ephemeral: true,
		Handler: func(ctx context.Context, args []string) (string, error) {
			if len(args) != 0 {
				return "Use /börse without extra arguments to view the server's virtual market.", nil
			}
			return executeStockMarket(ctx, database, "quote", "", 0)
		}}); err != nil {
		return err
	}
	if err := registry.Register(Definition{Name: "dividende", Description: "Claim today's configured virtual stock dividends.", Ephemeral: true,
		Handler: func(ctx context.Context, args []string) (string, error) {
			if len(args) != 0 {
				return "Use /dividende without extra arguments to claim today's portfolio payout.", nil
			}
			return executeStockMarket(ctx, database, "dividend", "", 0)
		}}); err != nil {
		return err
	}
	return registry.Register(Definition{Name: "invest", Description: "View and manage your virtual market investments.", Ephemeral: true,
		Subcommands: []SubcommandDefinition{
			{Name: "portfolio", Description: "View your shares in this server."},
			{Name: "buy", Description: "Buy virtual shares with Neko Coins.", Options: []OptionDefinition{
				{Name: "asset", Description: "Configured asset ID, shown by /börse.", Type: OptionString, Required: true},
				{Name: "shares", Description: "Whole shares to buy.", Type: OptionString, Required: true},
			}},
			{Name: "sell", Description: "Sell shares from your portfolio.", Options: []OptionDefinition{
				{Name: "asset", Description: "Configured asset ID.", Type: OptionString, Required: true},
				{Name: "shares", Description: "Whole shares to sell.", Type: OptionString, Required: true},
			}},
			{Name: "dividend", Description: "Claim today's configured virtual stock dividends."},
		},
		Handler: func(ctx context.Context, args []string) (string, error) {
			if len(args) == 0 {
				return "Choose invest portfolio, invest buy <asset> <shares>, or invest sell <asset> <shares>.", nil
			}
			action := args[0]
			switch action {
			case "portfolio":
				if len(args) != 1 {
					return "Use invest portfolio without extra arguments.", nil
				}
				return executeStockMarket(ctx, database, "portfolio", "", 0)
			case "buy", "sell":
				if len(args) != 3 || !catalogIDPattern.MatchString(args[1]) {
					return fmt.Sprintf("Use invest %s <configured-asset-id> <shares>.", action), nil
				}
				shares, err := positiveMarketInteger(args[2], 1_000_000_000)
				if err != nil {
					return "Choose a whole number of shares from 1 to 1000000000.", nil
				}
				return executeStockMarket(ctx, database, action, args[1], shares)
			case "dividend":
				if len(args) != 1 {
					return "Use invest dividend without extra arguments.", nil
				}
				return executeStockMarket(ctx, database, "dividend", "", 0)
			default:
				return "Choose invest portfolio, invest buy, invest sell, or invest dividend.", nil
			}
		}})
}

func registerCryptoCommands(registry *Registry, database CryptoDatabase) error {
	return registry.Register(Definition{Name: "crypto", Description: "Browse and trade this server's virtual tokens.", Ephemeral: true,
		Subcommands: []SubcommandDefinition{
			{Name: "market", Description: "View the server's configured virtual-token rates."},
			{Name: "wallet", Description: "View your virtual-token holdings in this server."},
			{Name: "buy", Description: "Buy whole virtual-token units with Neko Coins.", Options: []OptionDefinition{
				{Name: "asset", Description: "Configured token ID from the market.", Type: OptionString, Required: true},
				{Name: "units", Description: "Whole units to buy.", Type: OptionString, Required: true},
			}},
			{Name: "sell", Description: "Sell whole virtual-token units for Neko Coins.", Options: []OptionDefinition{
				{Name: "asset", Description: "Configured token ID.", Type: OptionString, Required: true},
				{Name: "units", Description: "Whole units to sell.", Type: OptionString, Required: true},
			}},
		}, Handler: func(ctx context.Context, args []string) (string, error) {
			return cryptoResponse(ctx, args, database)
		}})
}

func executeCrypto(ctx context.Context, database CryptoDatabase, action, assetID string, units int64) (string, error) {
	invocation, valid := InvocationFromContext(ctx)
	if !valid || !discordUserIDPattern.MatchString(invocation.GuildID) || !discordUserIDPattern.MatchString(invocation.UserID) ||
		invocation.RequestID == "" || len(invocation.RequestID) > 55 {
		return "The virtual-token market is available only in a server.", nil
	}
	var idempotencyKey string
	if action == "buy" || action == "sell" {
		idempotencyKey = "crypto-" + invocation.RequestID
	}
	result, err := database.CryptoMarket(ctx, invocation.GuildID, invocation.UserID, action, assetID, units,
		"crypto-"+invocation.RequestID, idempotencyKey)
	if err != nil {
		slog.WarnContext(ctx, "NekoDB economy operation failed", "command", "crypto", "error_class", safeEconomyErrorClass(err))
		return cryptoFailure(err), nil
	}
	market := result.CryptoMarket
	if result.Name != "crypto" || result.Kind != "economy.crypto.v1" || market == nil || market.Action != action ||
		market.GuildID != invocation.GuildID || market.UserID != invocation.UserID || market.TransactedAt.IsZero() ||
		market.DefinitionVersion == 0 || len(market.Quotes) > 16 || len(market.Holdings) > 16 {
		return "NekoDB returned an incomplete virtual-token result; no trade success is assumed.", nil
	}
	switch action {
	case "market":
		if len(market.Quotes) == 0 {
			return "No virtual tokens are configured for this server yet.", nil
		}
		var response strings.Builder
		response.WriteString("Virtual tokens · this server only · no real-world value\n")
		for _, quote := range market.Quotes {
			if !catalogIDPattern.MatchString(quote.AssetID) || !catalogLabelPattern.MatchString(quote.Name) || quote.PriceNekoCoins < 1 {
				return "NekoDB returned invalid market data; no trade success is assumed.", nil
			}
			fmt.Fprintf(&response, "**%s** (`%s`) — %d Neko Coins per unit\n", quote.Name, quote.AssetID, quote.PriceNekoCoins)
		}
		return strings.TrimSpace(response.String()), nil
	case "wallet":
		if market.NekoCoinBalance < 0 {
			return "NekoDB returned an invalid wallet balance.", nil
		}
		if len(market.Holdings) == 0 {
			return fmt.Sprintf("You have no virtual tokens in this server. Neko Coins wallet: %d.", market.NekoCoinBalance), nil
		}
		var response strings.Builder
		fmt.Fprintf(&response, "Your virtual-token holdings · Neko Coins wallet: %d\n", market.NekoCoinBalance)
		for _, holding := range market.Holdings {
			if !catalogIDPattern.MatchString(holding.AssetID) || !catalogLabelPattern.MatchString(holding.Name) || holding.Units < 1 || holding.Units > 1_000_000_000 {
				return "NekoDB returned invalid holdings data.", nil
			}
			fmt.Fprintf(&response, "**%s** (`%s`) — %d units\n", holding.Name, holding.AssetID, holding.Units)
		}
		return strings.TrimSpace(response.String()), nil
	case "buy", "sell":
		if market.AssetID != assetID || market.Units != units || market.UnitPrice < 1 || market.Total < 1 || market.NekoCoinBalance < 0 ||
			units > math.MaxInt64/market.UnitPrice || market.Total != units*market.UnitPrice {
			return "NekoDB returned an incomplete trade receipt; no trade success is assumed.", nil
		}
		direction := "bought"
		if action == "sell" {
			direction = "sold"
		}
		if result.Duplicate {
			return fmt.Sprintf("That trade is already recorded: %d units of `%s` %s for %d Neko Coins. Current wallet: %d.",
				units, assetID, direction, market.Total, market.NekoCoinBalance), nil
		}
		return fmt.Sprintf("%s %d units of `%s` for %d Neko Coins. Your wallet now holds %d Neko Coins. 🖤",
			strings.ToUpper(direction[:1])+direction[1:], units, assetID, market.Total, market.NekoCoinBalance), nil
	default:
		return "That virtual-token operation is unavailable.", nil
	}
}

func cryptoResponse(ctx context.Context, args []string, database CryptoDatabase) (string, error) {
	if len(args) == 0 {
		return "Choose `crypto market`, `crypto wallet`, `crypto buy <asset> <units>`, or `crypto sell <asset> <units>`. Virtual tokens have no real-world value.", nil
	}
	action := strings.ToLower(args[0])
	switch action {
	case "market", "wallet":
		if len(args) != 1 {
			return "Use `crypto market` or `crypto wallet` without extra arguments.", nil
		}
		return executeCrypto(ctx, database, action, "", 0)
	case "buy", "sell":
		if len(args) != 3 || !catalogIDPattern.MatchString(args[1]) {
			return fmt.Sprintf("Use `crypto %s <configured-asset-id> <whole-units>`.", action), nil
		}
		units, err := positiveMarketInteger(args[2], 1_000_000_000)
		if err != nil {
			return "Choose a whole number of units from 1 to 1000000000.", nil
		}
		return executeCrypto(ctx, database, action, args[1], units)
	default:
		return "Choose `crypto market`, `crypto wallet`, `crypto buy`, or `crypto sell`.", nil
	}
}

func cryptoFailure(err error) string {
	var remote interface{ ErrorCode() string }
	if errors.As(err, &remote) {
		switch remote.ErrorCode() {
		case "NOT_FOUND", "DISABLED":
			return "Virtual tokens are not configured or enabled for this server. Ask a server administrator to check the NekoDB command configuration."
		case "INSUFFICIENT_FUNDS":
			return "You don't have enough Neko Coins for that purchase."
		case "INSUFFICIENT_VIRTUAL_ASSETS":
			return "You don't hold enough of that virtual token to sell it."
		case "LIMIT_REACHED":
			return "That trade exceeds this server's configured virtual-token limits."
		case "TRANSACTION_CONFLICT":
			return "Your trade met a brief database update conflict. Retry the same interaction; no trade was recorded."
		case "IDEMPOTENCY_CONFLICT":
			return "That interaction ID was already used for a different trade; nothing was repeated."
		case "COMMIT_UNKNOWN":
			return "I couldn't confirm whether that trade was saved. Check your wallet before trying again."
		}
	}
	return "I couldn't confirm that virtual-token operation. Please check the market or wallet before retrying."
}

// safeEconomyErrorClass deliberately omits error text and request/user identifiers.
func safeEconomyErrorClass(err error) string {
	if err == nil {
		return "none"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	var remote interface{ ErrorCode() string }
	if errors.As(err, &remote) {
		switch remote.ErrorCode() {
		case "NOT_FOUND", "DISABLED", "COMMIT_UNKNOWN", "INSUFFICIENT_FUNDS", "INSUFFICIENT_VIRTUAL_ASSETS",
			"LIMIT_REACHED", "IDEMPOTENCY_CONFLICT", "COOLDOWN", "TRANSACTION_CONFLICT":
			return remote.ErrorCode()
		default:
			return "remote_error"
		}
	}
	return "transport_or_validation_error"
}

func executeStockMarket(ctx context.Context, database StockMarketDatabase, action, assetID string, shares int64) (string, error) {
	invocation, valid := InvocationFromContext(ctx)
	if !valid || !discordUserIDPattern.MatchString(invocation.GuildID) || !discordUserIDPattern.MatchString(invocation.UserID) ||
		invocation.RequestID == "" || len(invocation.RequestID) > 55 {
		return "The virtual Neko Coins market is available only in a server.", nil
	}
	idempotencyKey := "stocks-" + invocation.RequestID
	result, err := database.StockMarket(ctx, invocation.GuildID, invocation.UserID, action, assetID, shares,
		invocation.RequestID, idempotencyKey)
	if err != nil {
		slog.WarnContext(ctx, "NekoDB economy operation failed", "command", "stocks", "action", action, "error_class", safeEconomyErrorClass(err))
		return stockMarketFailure(err), nil
	}
	market := result.StockMarket
	if result.Name != "stocks" || result.Kind != "economy.stockmarket.v1" || market == nil || market.Action != action ||
		market.GuildID != invocation.GuildID || market.UserID != invocation.UserID {
		return "NekoDB returned an incomplete market result; no trade success is assumed.", nil
	}
	switch action {
	case "quote":
		if len(market.Quotes) == 0 {
			return "The virtual market has no configured assets yet. Ask a server administrator to configure it in NekoDB.", nil
		}
		var response strings.Builder
		response.WriteString("Virtual Neko Coins market — this server\n")
		for _, quote := range market.Quotes {
			fmt.Fprintf(&response, "**%s** (`%s`) — %d Neko Coins per share · UTC %s\n", quote.Name, quote.AssetID,
				quote.Price, quote.AsOf.UTC().Format("2006-01-02"))
		}
		response.WriteString("Prices move at most once per UTC day within each asset's configured limits. These assets have no real-world value.")
		if response.Len() > 1850 {
			return "The configured market is too large to display safely.", nil
		}
		return strings.TrimSpace(response.String()), nil
	case "portfolio":
		if len(market.Portfolio) == 0 {
			return "Your portfolio is empty in this server. Browse `/börse` before you invest. 🖤", nil
		}
		var response strings.Builder
		response.WriteString("Your virtual market portfolio in this server:\n")
		for _, position := range market.Portfolio {
			fmt.Fprintf(&response, "**%s** (`%s`) — %d shares\n", position.Name, position.AssetID, position.Shares)
		}
		return strings.TrimSpace(response.String()), nil
	case "buy":
		if market.AssetID != assetID || market.Shares != shares || market.UnitPrice < 1 || market.Total < 1 || market.Balance < 0 {
			return "NekoDB returned an incomplete purchase result; no trade success is assumed.", nil
		}
		if result.Duplicate {
			return fmt.Sprintf("That purchase is already on record: %d shares of `%s` for %d Neko Coins. Current wallet: %d Neko Coins.",
				shares, assetID, market.Total, market.Balance), nil
		}
		return fmt.Sprintf("Bought %d shares of `%s` for %d Neko Coins (%d each). Your wallet now holds %d Neko Coins. 🖤",
			shares, assetID, market.Total, market.UnitPrice, market.Balance), nil
	case "sell":
		if market.AssetID != assetID || market.Shares != shares || market.UnitPrice < 1 || market.Total < 1 || market.Balance < 0 {
			return "NekoDB returned an incomplete sale result; no trade success is assumed.", nil
		}
		if result.Duplicate {
			return fmt.Sprintf("That sale is already on record: %d shares of `%s` for %d Neko Coins. Current wallet: %d Neko Coins.",
				shares, assetID, market.Total, market.Balance), nil
		}
		return fmt.Sprintf("Sold %d shares of `%s` for %d Neko Coins (%d each). Your wallet now holds %d Neko Coins.",
			shares, assetID, market.Total, market.UnitPrice, market.Balance), nil
	case "dividend":
		if market.Dividend <= 0 || market.Balance < market.Dividend || !validDividendDay(market.DividendDay) {
			return "NekoDB returned an incomplete dividend record; no payout success is assumed.", nil
		}
		if result.Duplicate {
			return fmt.Sprintf("Today's %s portfolio dividend is already recorded: %d Neko Coins. Your wallet holds %d.",
				market.DividendDay, market.Dividend, market.Balance), nil
		}
		return fmt.Sprintf("Your portfolio earned %d Neko Coins in dividends for %s. Your wallet now holds %d. 🖤",
			market.Dividend, market.DividendDay, market.Balance), nil
	default:
		return "That market operation is unavailable.", nil
	}
}

var helpCategoryChoices = []OptionChoice{
	{Name: "All commands", Value: "all"},
	{Name: "Essentials", Value: "essentials"},
	{Name: "Neko Coins", Value: "economy"},
	{Name: "Neko Boutique", Value: "boutique"},
	{Name: "Music", Value: "music"},
	{Name: "Moderation", Value: "moderation"},
	{Name: "Modmail", Value: "modmail"},
	{Name: "Neko Styles", Value: "styles"},
	{Name: "Social", Value: "social"},
	{Name: "Games", Value: "games"},
}

func validCatalogProduct(product catalog.Product) bool {
	return catalogIDPattern.MatchString(product.ID) && catalogLabelPattern.MatchString(product.Name) && product.Price > 0 &&
		product.StockLimit >= 0 && product.StockLimit <= 1_000_000_000 && product.RemainingStock >= 0 &&
		product.RemainingStock <= product.StockLimit && (product.StockLimit != 0 || product.RemainingStock == 0) &&
		product.ValidNailMetadata() && product.ValidPreviewURL()
}

func appendCatalogPreview(response *strings.Builder, product catalog.Product) bool {
	if product.PreviewURL != "" {
		fmt.Fprintf(response, "Preview: <%s>\n", product.PreviewURL)
	}
	return response.Len() <= 1750
}

var ErrInvalidCommand = errors.New("invalid command")

type transactionConflict interface {
	IsTransactionConflict() bool
}

func isTransactionConflict(err error) bool {
	var conflict transactionConflict
	return errors.As(err, &conflict) && conflict.IsTransactionConflict()
}

type Handler func(context.Context, []string) (string, error)

// EmbedField is a bounded presentation field returned by commands that need
// richer Discord output without coupling command handlers to DiscordGo.
type EmbedField struct {
	Name   string
	Value  string
	Inline bool
}

// EmbedResponse is a presentation-only response. Embed values are validated
// and translated by the Discord adapter.
type EmbedResponse struct {
	Title       string
	Description string
	Color       int
	Fields      []EmbedField
}

type EmbedHandler func(context.Context, []string) (EmbedResponse, error)

// ModerationExecutor authorizes and durably processes one guild moderation request.
type ModerationExecutor interface {
	ExecuteModeration(context.Context, Invocation, string, string, string, time.Duration) (string, error)
}

// ModerationHistoryExecutor reads cases only after checking current Discord permissions.
type ModerationHistoryExecutor interface {
	ExecuteModerationHistory(context.Context, Invocation, int) (string, error)
}

// ModerationPurgeExecutor performs bounded, channel-scoped message deletion
// after checking fresh Discord authorization and persisting an intent.
type ModerationPurgeExecutor interface {
	ExecutePurge(context.Context, Invocation, string, int, string) (string, error)
}

// ModerationResolutionExecutor appends an authorized review to an unresolved
// case without repeating the original Discord action.
type ModerationResolutionExecutor interface {
	ExecuteModerationResolution(context.Context, Invocation, uint64, string, string) (string, error)
}

// ModerationReconciliationExecutor verifies a moderation case against the
// Discord audit log and records success only when evidence is unique.
type ModerationReconciliationExecutor interface {
	ExecuteModerationReconciliation(context.Context, Invocation, uint64) (string, error)
}

// MusicExecutor applies a guild-scoped music action and enforces voice-channel
// authorization. The command layer never calls a Lavalink node directly.
type MusicExecutor interface {
	ExecuteMusic(context.Context, Invocation, string, []string) (string, error)
}

type OptionType uint8

const (
	OptionString OptionType = iota + 1
	OptionUser
	OptionChannel
)

type OptionDefinition struct {
	Name         string
	Description  string
	Type         OptionType
	Required     bool
	Autocomplete bool
	Choices      []OptionChoice
}

// OptionChoice is a fixed, validated value offered by a string option.
type OptionChoice struct {
	Name  string
	Value string
}

// AutocompleteChoice is a bounded suggestion for a focused string option.
type AutocompleteChoice struct {
	Name  string
	Value string
}

// AutocompleteHandler returns context-scoped suggestions without performing a
// mutation. Discord accepts at most 25 choices per interaction.
type AutocompleteHandler func(context.Context, Invocation, string, string) ([]AutocompleteChoice, error)

type Definition struct {
	Name         string
	Description  string
	Options      []OptionDefinition
	Subcommands  []SubcommandDefinition
	Ephemeral    bool
	Handler      Handler
	EmbedHandler EmbedHandler
	Autocomplete AutocompleteHandler
}

// PrivateResponseError carries a safe user-facing message for a failure that
// must not be posted publicly. It never includes the underlying service error.
type PrivateResponseError struct {
	Message string
}

func (e *PrivateResponseError) Error() string {
	if e == nil {
		return "private command failure"
	}
	return e.Message
}

type SubcommandDefinition struct {
	Name        string
	Description string
	Options     []OptionDefinition
}

type Registry struct {
	commands   map[string]Definition
	experience func(context.Context, string, string, string) error
	persona    PersonaResponseDatabase
	public     community.Lookup
	counter    CountingDatabase
	counterMu  sync.Mutex
	blackjack  *BlackjackManager
	afk        *AFKManager
	outbreak   *OutbreakManager
	suggestion SuggestionPublisher
}

// CountingDatabase exposes the existing guild-scoped, durable NekoDB counter
// primitives. It deliberately has no local-storage fallback.
type CountingDatabase interface {
	CountingGet(context.Context, string) (int64, bool, error)
	CountingCompareAndSwap(context.Context, string, string, int64, bool, int64) (int64, error)
}

// TreeWaterDatabase records a guild-scoped, idempotent community counter.
type TreeWaterDatabase interface {
	WaterTreeCount(context.Context, string, string) (int64, bool, error)
}

// SuggestionPublisher delivers one user-submitted idea to a configured
// moderator-visible destination. Implementations must not disclose it publicly
// except in the configured channel.
type SuggestionPublisher interface {
	PublishSuggestion(context.Context, Invocation, string) error
}

func (r *Registry) SetSuggestionPublisher(publisher SuggestionPublisher) {
	if r != nil {
		r.suggestion = publisher
	}
}

type Invocation struct {
	GuildID         string
	UserID          string
	RequestID       string
	OccurredAt      time.Time
	Locale          string
	GatewayLatency  time.Duration
	VoiceChannelID  string
	Administrator   bool
	PrivateResponse bool
	// GuildMemberCheck verifies social recipients are members of the invoking
	// guild. Social actions fail closed when this check is unavailable.
	GuildMemberCheck GuildMemberChecker
}

// GuildMemberChecker confirms current membership without coupling commands to
// DiscordGo or any particular gateway transport.
type GuildMemberChecker interface {
	IsGuildMember(context.Context, string, string) (bool, error)
}

type invocationContextKey struct{}

func WithInvocation(ctx context.Context, invocation Invocation) context.Context {
	return context.WithValue(ctx, invocationContextKey{}, invocation)
}

func InvocationFromContext(ctx context.Context) (Invocation, bool) {
	if ctx == nil {
		return Invocation{}, false
	}
	invocation, ok := ctx.Value(invocationContextKey{}).(Invocation)
	return invocation, ok
}

func NewRegistry() *Registry { return &Registry{commands: make(map[string]Definition)} }

func (r *Registry) Register(definition Definition) error {
	if r == nil || r.commands == nil || !commandNamePattern.MatchString(definition.Name) ||
		strings.TrimSpace(definition.Description) == "" || len(definition.Description) > 100 || (definition.Handler == nil && definition.EmbedHandler == nil) ||
		len(definition.Options) > 25 || len(definition.Subcommands) > 25 || (len(definition.Subcommands) > 0 && len(definition.Options) > 0) {
		return ErrInvalidCommand
	}
	if !validOptions(definition.Options) {
		return ErrInvalidCommand
	}
	seenSubcommands := make(map[string]bool, len(definition.Subcommands))
	for _, subcommand := range definition.Subcommands {
		if !commandNamePattern.MatchString(subcommand.Name) || strings.TrimSpace(subcommand.Description) == "" ||
			len(subcommand.Description) > 100 || len(subcommand.Options) > 25 || seenSubcommands[subcommand.Name] ||
			!validOptions(subcommand.Options) {
			return ErrInvalidCommand
		}
		seenSubcommands[subcommand.Name] = true
	}
	if _, exists := r.commands[definition.Name]; exists {
		return ErrInvalidCommand
	}
	definition.Options = append([]OptionDefinition(nil), definition.Options...)
	cloneOptionChoices(definition.Options)
	definition.Subcommands = append([]SubcommandDefinition(nil), definition.Subcommands...)
	for index := range definition.Subcommands {
		definition.Subcommands[index].Options = append([]OptionDefinition(nil), definition.Subcommands[index].Options...)
		cloneOptionChoices(definition.Subcommands[index].Options)
	}
	r.commands[definition.Name] = definition
	return nil
}

// ProcessCountingMessage serializes local transitions and uses NekoDB's
// durable compare-and-swap so other bot processes cannot overwrite the same
// observed counter state.
func (r *Registry) ProcessCountingMessage(ctx context.Context, guildID, messageID, content string) string {
	if r == nil || r.counter == nil || ctx == nil || guildID == "" || messageID == "" {
		return "Counting is not configured in this server."
	}
	if !discordUserIDPattern.MatchString(messageID) {
		return "I couldn't safely record that count. Please try again later."
	}
	text := strings.TrimSpace(content)
	parsed, parseErr := strconv.ParseInt(text, 10, 64)
	validNumber := parseErr == nil && parsed > 0 && strconv.FormatInt(parsed, 10) == text

	r.counterMu.Lock()
	defer r.counterMu.Unlock()
	for attempt := 0; attempt < 8; attempt++ {
		current, exists, err := r.counter.CountingGet(ctx, guildID)
		if err != nil || current < 0 {
			return "I couldn't read the shared count safely, so nothing was changed."
		}
		if !exists {
			current = 0
		}
		if current == int64(^uint64(0)>>1) {
			return "The shared count reached its supported limit. Please contact a server administrator."
		}
		correct := validNumber && parsed == current+1
		if current == 0 && !correct {
			return "Not quite — the count starts at 1. Try again!"
		}
		next := int64(0)
		if correct {
			next = current + 1
		}
		value, err := r.counter.CountingCompareAndSwap(ctx, guildID, messageID, current, exists, next)
		if err != nil {
			if isIdempotencyConflict(err) {
				return "That message was already processed; the shared count was left unchanged."
			}
			if isCounterConflict(err) {
				continue
			}
			return "I couldn't save that count safely. Please try again later."
		}
		if correct {
			return fmt.Sprintf("%d — nicely counted!", value)
		}
		return "That wasn't the next number, so we reset to 1. Start us off with 1!"
	}
	return "The shared count is busy. Please try your number again in a moment."
}

func (r *Registry) CountingEnabled() bool { return r != nil && r.counter != nil }

func isIdempotencyConflict(err error) bool {
	var remote interface{ ErrorCode() string }
	return errors.As(err, &remote) && remote.ErrorCode() == "IDEMPOTENCY_CONFLICT"
}

func isRemoteErrorCode(err error, code string) bool {
	var remote interface{ ErrorCode() string }
	return errors.As(err, &remote) && remote.ErrorCode() == code
}

func isInsufficientFunds(err error) bool {
	var insufficient interface{ IsInsufficientFunds() bool }
	return errors.As(err, &insufficient) && insufficient.IsInsufficientFunds()
}

func isCounterConflict(err error) bool {
	var remote interface{ ErrorCode() string }
	return errors.As(err, &remote) && remote.ErrorCode() == "COUNTER_CONFLICT"
}

func validOptions(options []OptionDefinition) bool {
	seen := make(map[string]bool, len(options))
	for _, option := range options {
		if !commandNamePattern.MatchString(option.Name) || strings.TrimSpace(option.Description) == "" ||
			len(option.Description) > 100 || (option.Type != OptionString && option.Type != OptionUser && option.Type != OptionChannel) || seen[option.Name] {
			return false
		}
		if option.Autocomplete && option.Type != OptionString {
			return false
		}
		if len(option.Choices) > 25 || (len(option.Choices) > 0 && (option.Type != OptionString || option.Autocomplete)) {
			return false
		}
		choiceNames := make(map[string]struct{}, len(option.Choices))
		choiceValues := make(map[string]struct{}, len(option.Choices))
		for _, choice := range option.Choices {
			if strings.TrimSpace(choice.Name) == "" || len([]rune(choice.Name)) > 100 || choice.Value == "" || len([]rune(choice.Value)) > 100 {
				return false
			}
			if _, exists := choiceNames[choice.Name]; exists {
				return false
			}
			if _, exists := choiceValues[choice.Value]; exists {
				return false
			}
			choiceNames[choice.Name], choiceValues[choice.Value] = struct{}{}, struct{}{}
		}
		seen[option.Name] = true
	}
	return true
}

func cloneOptionChoices(options []OptionDefinition) {
	for index := range options {
		options[index].Choices = append([]OptionChoice(nil), options[index].Choices...)
	}
}

// ModmailExecutor configures one private destination and reports its safe status.
type ModmailExecutor interface {
	SetChannel(context.Context, string, string, string) error
	CommandStatus(context.Context, string) (bool, bool, error)
	Reply(context.Context, string, string, string, string, string) error
	Session(context.Context, string, string, string) (nekodbv1.ModmailSession, error)
	TransitionSession(context.Context, string, string, string, string, string) (nekodbv1.ModmailSession, error)
}

// ModmailTranscriptExecutor reads one exact-session page. It is optional so
// deployments without transcript support do not advertise a nonfunctional command.
type ModmailTranscriptExecutor interface {
	ReadTranscript(context.Context, string, string, string, string, int) (nekodbv1.ModmailTranscriptPage, uint64, error)
}

// RegisterModmailCommands adds the nested administrator-only Modmail commands.
func (r *Registry) RegisterModmailCommands(executor ModmailExecutor) error {
	if r == nil || executor == nil || r.commands["modmail"].Name != "" {
		return ErrInvalidCommand
	}
	subcommands := []SubcommandDefinition{
		{Name: "set-channel", Description: "Set the existing private Modmail channel.", Options: []OptionDefinition{{Name: "channel", Description: "Private team text channel.", Type: OptionChannel, Required: true}}},
		{Name: "status", Description: "Check whether private Modmail delivery is ready."},
		{Name: "reply", Description: "Send a private staff reply to a member.", Options: []OptionDefinition{
			{Name: "user", Description: "Member who contacted Modmail.", Type: OptionUser, Required: true},
			{Name: "message", Description: "Reply text sent privately to the member.", Type: OptionString, Required: true},
		}},
		{Name: "session", Description: "Inspect a member's private Modmail session.", Options: []OptionDefinition{{Name: "user", Description: "Member who contacted Modmail.", Type: OptionUser, Required: true}}},
		{Name: "assign", Description: "Assign an open Modmail session to yourself.", Options: []OptionDefinition{{Name: "user", Description: "Member who contacted Modmail.", Type: OptionUser, Required: true}}},
		{Name: "release", Description: "Release a Modmail session assigned to you.", Options: []OptionDefinition{{Name: "user", Description: "Member who contacted Modmail.", Type: OptionUser, Required: true}}},
		{Name: "close", Description: "Close an open Modmail session.", Options: []OptionDefinition{{Name: "user", Description: "Member who contacted Modmail.", Type: OptionUser, Required: true}}},
		{Name: "reopen", Description: "Reopen a closed Modmail session.", Options: []OptionDefinition{{Name: "user", Description: "Member who contacted Modmail.", Type: OptionUser, Required: true}}},
	}
	transcriptReader, supportsTranscripts := executor.(ModmailTranscriptExecutor)
	if supportsTranscripts {
		subcommands = append(subcommands, SubcommandDefinition{Name: "transcript", Description: "Read a private encrypted Modmail transcript.", Options: []OptionDefinition{
			{Name: "user", Description: "Member who contacted Modmail.", Type: OptionUser, Required: true},
			{Name: "cursor", Description: "Optional continuation cursor from the previous private page.", Type: OptionString},
		}})
	}
	return r.Register(Definition{Name: "modmail", Description: "Configure and inspect private Modmail delivery.", Ephemeral: true,
		Subcommands: subcommands,
		Handler: func(ctx context.Context, args []string) (string, error) {
			invocation, valid := InvocationFromContext(ctx)
			if !valid || invocation.GuildID == "" || invocation.UserID == "" || !invocation.Administrator {
				return "Only server administrators can configure or inspect Modmail.", nil
			}
			if len(args) == 0 {
				return "Choose `set-channel` or `status`.", nil
			}
			switch args[0] {
			case "set-channel":
				channelID := ""
				if len(args) == 2 {
					channelID = normalizeChannelID(args[1])
				}
				if len(args) != 2 || invocation.RequestID == "" || channelID == "" {
					return "Choose an existing text channel for the private Modmail destination.", nil
				}
				if err := executor.SetChannel(ctx, invocation.GuildID, channelID, invocation.RequestID); err != nil {
					return "I couldn't verify or save that private Modmail channel.", nil
				}
				return "The private Modmail channel is configured and ready.", nil
			case "status":
				if len(args) != 1 {
					return "Use Modmail status without extra options.", nil
				}
				configured, available, err := executor.CommandStatus(ctx, invocation.GuildID)
				if err != nil {
					return "Modmail status is temporarily unavailable.", nil
				}
				if !configured {
					return "The Modmail listener is ready, but no destination channel is configured.", nil
				}
				if !available {
					return "A Modmail channel is configured, but delivery is currently unavailable.", nil
				}
				return "The Modmail listener is ready and can deliver to its private channel.", nil
			case "reply":
				if len(args) != 3 || invocation.RequestID == "" || !discordUserIDPattern.MatchString(args[1]) || strings.TrimSpace(args[2]) == "" {
					return "Choose a member and provide a reply message.", nil
				}
				if err := executor.Reply(ctx, invocation.GuildID, invocation.UserID, args[1], args[2], invocation.RequestID); err != nil {
					var transcriptFailure interface{ IsTranscriptUnavailable() bool }
					if errors.As(err, &transcriptFailure) && transcriptFailure.IsTranscriptUnavailable() {
						return "Your private reply was delivered, but its encrypted transcript could not be confirmed. Check the archive before retrying.", nil
					}
					return "I couldn't confirm delivery of that private Modmail reply. Check its status before trying again.", nil
				}
				return "Your private Modmail reply was delivered.", nil
			case "session":
				if len(args) != 2 || !discordUserIDPattern.MatchString(args[1]) {
					return "Choose a member who contacted Modmail.", nil
				}
				session, err := executor.Session(ctx, invocation.GuildID, invocation.UserID, args[1])
				if err != nil {
					return "I couldn't retrieve that Modmail session.", nil
				}
				assignment := "unassigned"
				if session.AssignedTo != "" {
					assignment = "assigned to <@" + session.AssignedTo + ">"
				}
				return fmt.Sprintf("Modmail session for <@%s>: **%s**, %s (generation %d).", args[1], session.State, assignment, session.Generation), nil
			case "transcript":
				if !invocation.PrivateResponse {
					return "For privacy, read Modmail transcripts only with the private slash command. No transcript was read.", nil
				}
				if !supportsTranscripts || (len(args) != 2 && len(args) != 3) || !discordUserIDPattern.MatchString(args[1]) ||
					(len(args) == 3 && len(args[2]) > 256) {
					return "Choose a member and, when continuing, a valid transcript cursor.", nil
				}
				cursor := ""
				if len(args) == 3 {
					cursor = args[2]
				}
				page, generation, err := transcriptReader.ReadTranscript(ctx, invocation.GuildID, invocation.UserID, args[1], cursor, 5)
				if err != nil {
					return "The encrypted Modmail transcript is unavailable or transcript archiving is disabled.", nil
				}
				return formatModmailTranscript(page, generation), nil

			case "assign", "release", "close", "reopen":
				if len(args) != 2 || invocation.RequestID == "" || !discordUserIDPattern.MatchString(args[1]) {
					return "Choose a member who contacted Modmail.", nil
				}
				session, err := executor.TransitionSession(ctx, invocation.GuildID, invocation.UserID, args[1], args[0], invocation.RequestID)
				if err != nil {
					return "That Modmail session could not be changed; check whether it is closed or assigned to another moderator.", nil
				}
				assignment := "unassigned"
				if session.AssignedTo != "" {
					assignment = "assigned to <@" + session.AssignedTo + ">"
				}
				return fmt.Sprintf("Modmail session for <@%s> is **%s**, %s; generation %d.", args[1], session.State, assignment, session.Generation), nil
			default:
				return "Choose `set-channel`, `status`, `session`, `assign`, `release`, `close`, `reopen`, `reply`, or `transcript`.", nil
			}
		}})
}

func formatModmailTranscript(page nekodbv1.ModmailTranscriptPage, generation uint64) string {
	var response strings.Builder
	fmt.Fprintf(&response, "Private Modmail transcript · session %d\n", generation)
	for _, entry := range page.Entries {
		role := "Member"
		if entry.Direction == "staff" {
			role = "Staff"
		}
		content := safeTranscriptLine(entry.Content, 160)
		line := fmt.Sprintf("[%s] %s: %s\n", entry.CreatedAt.UTC().Format("2006-01-02 15:04 UTC"), role, content)
		if response.Len()+len(line) > 1650 {
			response.WriteString("Earlier entries are omitted from this page display.\n")
			break
		}
		response.WriteString(line)
	}
	if len(page.Entries) == 0 {
		response.WriteString("No unexpired transcript messages are available for this session.\n")
	}
	if page.More && page.Cursor != "" {
		cursor := safeTranscriptLine(page.Cursor, 256)
		response.WriteString("Continue privately with cursor: `")
		response.WriteString(cursor)
		response.WriteByte('`')
	}
	return response.String()
}

func safeTranscriptLine(value string, maxRunes int) string {
	value = strings.ReplaceAll(value, "@", "@\u200b")
	value = strings.Map(func(character rune) rune {
		switch {
		case character == '`':
			return 'ˋ'
		case character == '\n' || character == '\r' || character == '\t' || character < 0x20:
			return ' '
		default:
			return character
		}
	}, value)
	runes := []rune(value)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "…"
	}
	return value
}

func (r *Registry) Definition(name string) (Definition, bool) {
	if r == nil {
		return Definition{}, false
	}
	definition, ok := r.commands[name]
	definition.Options = append([]OptionDefinition(nil), definition.Options...)
	cloneOptionChoices(definition.Options)
	definition.Subcommands = append([]SubcommandDefinition(nil), definition.Subcommands...)
	for index := range definition.Subcommands {
		definition.Subcommands[index].Options = append([]OptionDefinition(nil), definition.Subcommands[index].Options...)
		cloneOptionChoices(definition.Subcommands[index].Options)
	}
	return definition, ok
}

// Autocomplete returns sanitized, bounded suggestions for a declared focused
// option. A command without an autocomplete handler yields no suggestions.
func (r *Registry) Autocomplete(ctx context.Context, name, option, query string, invocation Invocation) ([]AutocompleteChoice, error) {
	if r == nil || ctx == nil || option == "" || len(query) > 100 {
		return nil, ErrInvalidCommand
	}
	definition, ok := r.commands[name]
	if !ok || definition.Autocomplete == nil {
		return nil, nil
	}
	declared := false
	for _, candidate := range definition.Options {
		if candidate.Name == option && candidate.Autocomplete {
			declared = true
			break
		}
	}
	if !declared || invocation.GuildID == "" || invocation.UserID == "" {
		return nil, nil
	}
	choices, err := definition.Autocomplete(ctx, invocation, option, query)
	if err != nil {
		return nil, err
	}
	clean := make([]AutocompleteChoice, 0, min(25, len(choices)))
	seen := make(map[string]struct{}, 25)
	for _, choice := range choices {
		if len(clean) == 25 {
			break
		}
		if strings.TrimSpace(choice.Name) == "" || len([]rune(choice.Name)) > 100 || choice.Value == "" || len([]rune(choice.Value)) > 100 {
			continue
		}
		if _, exists := seen[choice.Value]; exists {
			continue
		}
		seen[choice.Value] = struct{}{}
		clean = append(clean, choice)
	}
	return clean, nil
}

func (r *Registry) Names() []string {
	if r == nil {
		return nil
	}
	names := make([]string, 0, len(r.commands))
	for name := range r.commands {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// RegisterModerationCommands adds shared slash, prefix, and mention handlers.
// The executor is responsible for current Discord authorization and durable
// intent/outcome handling; these commands do not run without an executor.
func (r *Registry) RegisterModerationCommands(executor ModerationExecutor) error {
	if r == nil || executor == nil {
		return ErrInvalidCommand
	}
	historyExecutor, supportsHistory := executor.(ModerationHistoryExecutor)
	purgeExecutor, supportsPurge := executor.(ModerationPurgeExecutor)
	resolutionExecutor, supportsResolution := executor.(ModerationResolutionExecutor)
	reconciliationExecutor, supportsReconciliation := executor.(ModerationReconciliationExecutor)
	definitions := []struct {
		name        string
		description string
		usesTimeout bool
	}{
		{"warn", "Send a private moderation warning to a member.", false},
		{"timeout", "Temporarily restrict a member from communicating.", true},
		{"kick", "Remove a member from this server.", false},
		{"ban", "Ban a member from this server.", false},
		{"unban", "Remove a user's ban from this server.", false},
	}
	for _, entry := range definitions {
		if _, exists := r.commands[entry.name]; exists {
			return ErrInvalidCommand
		}
	}
	if supportsHistory {
		if _, exists := r.commands["cases"]; exists {
			return ErrInvalidCommand
		}
	}
	if supportsPurge {
		if _, exists := r.commands["purge"]; exists {
			return ErrInvalidCommand
		}
	}
	if supportsResolution {
		if _, exists := r.commands["case-resolve"]; exists {
			return ErrInvalidCommand
		}
	}
	if supportsReconciliation {
		if _, exists := r.commands["case-reconcile"]; exists {
			return ErrInvalidCommand
		}
	}
	for _, entry := range definitions {
		action := entry.name
		options := []OptionDefinition{{Name: "target", Description: "Member or user to moderate.", Type: OptionUser, Required: true}}
		if entry.usesTimeout {
			options = append(options, OptionDefinition{Name: "duration", Description: "Timeout duration, such as 30m or 2h.", Type: OptionString, Required: true})
		}
		options = append(options, OptionDefinition{Name: "reason", Description: "Optional reason, up to 512 bytes.", Type: OptionString})
		if err := r.Register(Definition{Name: action, Description: entry.description, Options: options, Ephemeral: true,
			Handler: func(ctx context.Context, args []string) (string, error) {
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Moderation commands are available only inside a server.", nil
				}
				if len(args) == 0 {
					return "Choose a valid member and review the command options.", nil
				}
				targetID := normalizeUserID(args[0])
				if targetID == "" {
					return "Choose a valid Discord user.", nil
				}
				var duration time.Duration
				reasonIndex := 1
				if entry.usesTimeout {
					if len(args) < 2 {
						return "Provide a timeout duration such as 30m or 2h.", nil
					}
					parsed, err := time.ParseDuration(args[1])
					if err != nil || parsed <= 0 || parsed > 28*24*time.Hour || parsed%time.Millisecond != 0 {
						return "Choose a timeout from 1ms to 28 days.", nil
					}
					duration, reasonIndex = parsed, 2
				}
				if len(args) > reasonIndex && len(strings.Join(args[reasonIndex:], " ")) > 512 {
					return "Keep the moderation reason within 512 bytes.", nil
				}
				reason := ""
				if len(args) > reasonIndex {
					reason = strings.Join(args[reasonIndex:], " ")
				}
				return executor.ExecuteModeration(ctx, invocation, action, targetID, reason, duration)
			}}); err != nil {
			return err
		}
	}
	if supportsPurge {
		if err := r.Register(Definition{Name: "purge", Description: "Remove up to 100 recent messages from a text channel.", Ephemeral: true,
			Options: []OptionDefinition{
				{Name: "channel", Description: "Guild text or announcement channel to clean.", Type: OptionChannel, Required: true},
				{Name: "limit", Description: "Maximum number of recent messages to remove, from 1 to 100.", Type: OptionString, Required: true},
				{Name: "reason", Description: "Optional audit reason, up to 512 bytes.", Type: OptionString},
			},
			Handler: func(ctx context.Context, args []string) (string, error) {
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Message purge is available only inside a server.", nil
				}
				if len(args) < 2 || len(args) > 3 {
					return "Provide a text channel and a purge limit from 1 to 100.", nil
				}
				channelID := normalizeChannelID(args[0])
				limit, err := strconv.Atoi(args[1])
				if channelID == "" || err != nil || limit < 1 || limit > 100 {
					return "Choose a valid text channel and a purge limit from 1 to 100.", nil
				}
				reason := ""
				if len(args) == 3 {
					reason = args[2]
					if len(reason) > 512 {
						return "Keep the purge reason within 512 bytes.", nil
					}
				}
				return purgeExecutor.ExecutePurge(ctx, invocation, channelID, limit, reason)
			}}); err != nil {
			return err
		}
	}
	if supportsHistory {
		if err := r.Register(Definition{Name: "cases", Description: "Show recent moderation cases for this server.", Ephemeral: true,
			Options: []OptionDefinition{{Name: "limit", Description: "Number of recent cases to show, from 1 to 8.", Type: OptionString}},
			Handler: func(ctx context.Context, args []string) (string, error) {
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" {
					return "Moderation history is available only inside a server.", nil
				}
				limit := 5
				if len(args) > 1 {
					return "Provide one history limit from 1 to 8.", nil
				}
				if len(args) == 1 {
					parsed, err := strconv.Atoi(args[0])
					if err != nil || parsed < 1 || parsed > 8 {
						return "Choose a history limit from 1 to 8.", nil
					}
					limit = parsed
				}
				return historyExecutor.ExecuteModerationHistory(ctx, invocation, limit)
			}}); err != nil {
			return err
		}
	}
	if supportsResolution {
		if err := r.Register(Definition{Name: "case-resolve", Description: "Append a private, audited review to an unresolved case.", Ephemeral: true,
			Options: []OptionDefinition{
				{Name: "case-number", Description: "Positive case number to review.", Type: OptionString, Required: true},
				{Name: "outcome", Description: "Observed outcome: succeeded or failed.", Type: OptionString, Required: true,
					Choices: []OptionChoice{{Name: "Succeeded", Value: "succeeded"}, {Name: "Failed", Value: "failed"}}},
				{Name: "evidence", Description: "Brief evidence note, up to 512 characters.", Type: OptionString, Required: true},
			}, Handler: func(ctx context.Context, args []string) (string, error) {
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Case review is available only inside a server.", nil
				}
				if len(args) < 3 {
					return "Provide a case number, an observed outcome, and an evidence note.", nil
				}
				number, err := strconv.ParseUint(args[0], 10, 64)
				if err != nil || number == 0 {
					return "Choose a positive moderation case number.", nil
				}
				outcome := strings.ToLower(strings.TrimSpace(args[1]))
				if outcome != "succeeded" && outcome != "failed" {
					return "Choose the observed outcome: succeeded or failed.", nil
				}
				note := strings.Join(args[2:], " ")
				if len(note) == 0 || len(note) > 512 {
					return "Provide an evidence note from 1 to 512 bytes.", nil
				}
				return resolutionExecutor.ExecuteModerationResolution(ctx, invocation, number, outcome, note)
			}}); err != nil {
			return err
		}
	}
	if supportsReconciliation {
		if err := r.Register(Definition{Name: "case-reconcile", Description: "Verify an unresolved case against Discord's audit log.", Ephemeral: true,
			Options: []OptionDefinition{{Name: "case-number", Description: "Positive unresolved case number to verify.", Type: OptionString, Required: true}},
			Handler: func(ctx context.Context, args []string) (string, error) {
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Case verification is available only inside a server.", nil
				}
				if !invocation.PrivateResponse {
					return "Use the private slash command to verify a moderation case.", nil
				}
				if len(args) != 1 {
					return "Provide one moderation case number.", nil
				}
				number, err := strconv.ParseUint(args[0], 10, 64)
				if err != nil || number == 0 {
					return "Choose a positive moderation case number.", nil
				}
				return reconciliationExecutor.ExecuteModerationReconciliation(ctx, invocation, number)
			}}); err != nil {
			return err
		}
	}
	return nil
}

// RegisterMusicCommands registers the shared prefix, mention, and slash music
// commands. Voice and player policy stays in the executor.
func (r *Registry) RegisterMusicCommands(executor MusicExecutor) error {
	if r == nil || executor == nil {
		return ErrInvalidCommand
	}
	entries := []struct {
		name        string
		description string
		options     []OptionDefinition
	}{
		{"play", "Play a track or add a supported playlist to this server's queue.", []OptionDefinition{{Name: "query", Description: "YouTube title, spotify: search, or supported track or playlist URL.", Type: OptionString, Required: true}}},
		{"skip", "Skip the current track.", nil},
		{"stop", "Stop playback and clear this server's queue.", nil},
		{"pause", "Pause the current track.", nil},
		{"resume", "Resume the current track.", nil},
		{"queue", "Show this server's music queue.", nil},
		{"nowplaying", "Show the current track.", nil},
		{"leave", "Disconnect the bot from this server's voice channel.", nil},
		{"volume", "Set playback volume from 0 to 100.", []OptionDefinition{{Name: "percent", Description: "Volume from 0 to 100.", Type: OptionString, Required: true}}},
		{"shuffle", "Shuffle this server's upcoming tracks.", nil},
		{"repeat", "Set repeat mode to off, all, or one.", []OptionDefinition{{Name: "mode", Description: "Repeat mode: off, all, or one.", Type: OptionString, Required: true}}},
		{"seek", "Seek within the current track.", []OptionDefinition{{Name: "position", Description: "Seconds or a time such as 1:30.", Type: OptionString, Required: true}}},
		{"remove", "Remove a queued track by position.", []OptionDefinition{{Name: "position", Description: "One-based upcoming queue position.", Type: OptionString, Required: true}}},
		{"move", "Move a queued track to another position.", []OptionDefinition{
			{Name: "from", Description: "Current one-based upcoming position.", Type: OptionString, Required: true},
			{Name: "to", Description: "New one-based upcoming position.", Type: OptionString, Required: true},
		}},
		{"clear", "Clear upcoming tracks and keep the current one playing.", nil},
	}
	for _, entry := range entries {
		if _, exists := r.commands[entry.name]; exists {
			return ErrInvalidCommand
		}
	}
	for _, entry := range entries {
		action := entry.name
		if err := r.Register(Definition{Name: action, Description: entry.description, Options: entry.options, Ephemeral: true,
			Handler: func(ctx context.Context, args []string) (string, error) {
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" {
					return "Music commands are available only inside a server.", nil
				}
				if action == "play" {
					query := strings.TrimSpace(strings.Join(args, " "))
					if query == "" || len([]rune(query)) > 256 || strings.ContainsAny(query, "\r\n") {
						return "Give me a track title, spotify: search, or supported track or playlist URL, up to 256 characters.", nil
					}
					args = []string{query}
				}
				if action == "volume" {
					if len(args) != 1 {
						return "Choose a volume from 0 to 100.", nil
					}
					value, err := strconv.Atoi(args[0])
					if err != nil || value < 0 || value > 100 {
						return "Choose a volume from 0 to 100.", nil
					}
				} else if action == "move" {
					if len(args) != 2 {
						return "Give the queued track's current and new positions.", nil
					}
					for _, arg := range args {
						value, err := strconv.Atoi(arg)
						if err != nil || value < 1 {
							return "Queue positions start at 1.", nil
						}
					}
				} else if action == "repeat" || action == "seek" || action == "remove" {
					if len(args) != 1 || strings.TrimSpace(args[0]) != args[0] || args[0] == "" {
						return "This music command requires one valid option.", nil
					}
				} else if action != "play" && len(args) != 0 {
					return "This music command does not take extra arguments.", nil
				}
				return executor.ExecuteMusic(ctx, invocation, action, append([]string(nil), args...))
			}}); err != nil {
			return err
		}
	}
	return nil
}

func (r *Registry) Execute(ctx context.Context, name string, arguments []string) (string, bool, error) {
	response, ok, err := r.ExecuteRich(ctx, name, arguments)
	if response.Content == "" && response.Embed != nil {
		return response.Embed.Description, ok, err
	}
	return response.Content, ok, err
}

// CommandResponse contains exactly one response form, either plain text or an
// embed. ExecuteRich preserves the existing Handler behavior for old commands.
type CommandResponse struct {
	Content string
	Embed   *EmbedResponse
}

func (r *Registry) ExecuteRich(ctx context.Context, name string, arguments []string) (CommandResponse, bool, error) {
	definition, ok := r.Definition(name)
	if !ok {
		return CommandResponse{}, false, nil
	}
	if ctx == nil {
		return CommandResponse{}, true, ErrInvalidCommand
	}
	args := append([]string(nil), arguments...)
	if name == "modmail" && len(args) >= 4 && args[0] == "reply" {
		args = append(args[:2], strings.Join(args[2:], " "))
	}
	if definition.EmbedHandler != nil {
		response, err := definition.EmbedHandler(ctx, args)
		if err != nil {
			return CommandResponse{}, true, fmt.Errorf("command %s failed: %w", name, err)
		}
		return CommandResponse{Embed: &response}, true, nil
	}
	response, err := definition.Handler(ctx, args)
	if err != nil {
		return CommandResponse{}, true, fmt.Errorf("command %s failed: %w", name, err)
	}
	return CommandResponse{Content: response}, true, nil
}

// ParsePrefix supports Neko-Tori's `nya!` prefix and direct bot mentions. It
// does not parse commands from bots or empty arguments.
func ParsePrefix(content, botID string) (name string, arguments []string, matched bool) {
	content = strings.TrimSpace(content)
	if strings.HasPrefix(content, "nya!") {
		content = strings.TrimSpace(strings.TrimPrefix(content, "nya!"))
	} else {
		if botID == "" {
			return "", nil, false
		}
		mention := "<@" + botID + ">"
		mentionNick := "<@!" + botID + ">"
		if strings.HasPrefix(content, mentionNick) {
			content = strings.TrimSpace(strings.TrimPrefix(content, mentionNick))
		} else if strings.HasPrefix(content, mention) {
			content = strings.TrimSpace(strings.TrimPrefix(content, mention))
		} else {
			return "", nil, false
		}
	}
	parts := strings.Fields(content)
	if len(parts) == 0 {
		return "", nil, false
	}
	arguments = append([]string(nil), parts[1:]...)
	name = strings.ToLower(parts[0])
	if name == "givemoney" {
		name = "pay"
	}
	return name, arguments, true
}

// IsBotMentionOnly matches a message containing only this bot's mention. It
// deliberately does not accept surrounding prose or another user's mention.
func IsBotMentionOnly(content, botID string) bool {
	content, botID = strings.TrimSpace(content), strings.TrimSpace(botID)
	if botID == "" {
		return false
	}
	return content == "<@"+botID+">" || content == "<@!"+botID+">"
}

type HealthDatabase interface{ Health(context.Context) error }

// PersonaResponseDatabase reads one configured, data-only NekoDB response.
type PersonaResponseDatabase interface {
	MentionResponse(context.Context, string, string, string) (string, error)
}

// LocalizedPersonaResponseDatabase optionally selects configured responses for
// a Discord guild locale while preserving adapters with the legacy method.
type LocalizedPersonaResponseDatabase interface {
	MentionResponseForLocale(context.Context, string, string, string, string) (string, error)
}

// DailyPersonaResponseDatabase optionally supplies versioned daily copy from
// NekoDB. The caller falls back to the built-in response if the pool is absent.
type DailyPersonaResponseDatabase interface {
	DailyRewardResponse(context.Context, string, string, string, string) (string, error)
}

// MentionResponse returns false when NekoDB has no usable configured response.
func (r *Registry) MentionResponse(ctx context.Context, guildID, userID, messageID string) (string, bool) {
	return r.MentionResponseForLocale(ctx, guildID, userID, messageID, "")
}

// MentionResponseForLocale returns a configured response, falling back to the
// legacy adapter method when locale-aware selection is not supported.
func (r *Registry) MentionResponseForLocale(ctx context.Context, guildID, userID, messageID, locale string) (string, bool) {
	if r == nil || r.persona == nil || ctx == nil || guildID == "" || userID == "" || messageID == "" {
		return "", false
	}
	var response string
	var err error
	if localized, ok := r.persona.(LocalizedPersonaResponseDatabase); ok {
		response, err = localized.MentionResponseForLocale(ctx, guildID, userID, messageID, locale)
	} else {
		response, err = r.persona.MentionResponse(ctx, guildID, userID, messageID)
	}
	return response, err == nil && response != ""
}

func (r *Registry) dailyRewardResponse(ctx context.Context, guildID, userID, requestID, locale string) (string, bool) {
	if r == nil || r.persona == nil || ctx == nil || guildID == "" || userID == "" || requestID == "" {
		return "", false
	}
	database, ok := r.persona.(DailyPersonaResponseDatabase)
	if !ok {
		return "", false
	}
	response, err := database.DailyRewardResponse(ctx, guildID, userID, requestID, locale)
	return response, err == nil && response != ""
}

// SocialDatabase provides atomic, guild-scoped consent and interaction writes.
type SocialDatabase interface {
	SetSocialConsent(context.Context, string, string, bool, string) (bool, error)
	ApplySocialAction(context.Context, string, string, string, string, string) (bool, error)
}

// RelationshipDatabase manages the consent-based relationship lifecycle in NekoDB.
type RelationshipDatabase interface {
	Relationship(context.Context, string, string, string, string, string) (nekodbv1.RelationshipResult, bool, bool, error)
}

type SocialConsentRequiredError interface{ IsSocialConsentRequired() bool }
type SocialCooldownError interface{ IsSocialCooldown() bool }

func relationshipCommandHandler(database RelationshipDatabase, command string) Handler {
	return func(ctx context.Context, args []string) (string, error) {
		invocation, valid := InvocationFromContext(ctx)
		if !valid || invocation.GuildID == "" || invocation.UserID == "" {
			return "Relationship commands are available only inside a server.", nil
		}
		if command == "get" {
			if len(args) != 0 {
				return "Use marriage without extra arguments.", nil
			}
			item, found, _, err := database.Relationship(ctx, invocation.GuildID, invocation.UserID, "", "get", "")
			if err != nil {
				return "I couldn't read your relationship status right now.", nil
			}
			if !found {
				return "You don't have a pending proposal or active relationship in this server.", nil
			}
			if item.Status == "pending" {
				if item.RecipientID == invocation.UserID {
					return fmt.Sprintf("You have a pending proposal from member `%s`. Use `marry accept` or `marry decline`.", item.ProposerID), nil
				}
				return fmt.Sprintf("Your proposal to member `%s` is waiting for their response.", item.RecipientID), nil
			}
			return fmt.Sprintf("Your relationship with member `%s` is active in this server.", relationshipPeer(item, invocation.UserID)), nil
		}
		if invocation.RequestID == "" {
			return "I couldn't securely identify this request. Please try again.", nil
		}
		action := command
		targetID := ""
		if command == "marry" {
			if len(args) == 0 {
				return "Choose `propose`, `accept`, `decline`, or `cancel`.", nil
			}
			action = args[0]
			switch action {
			case "propose":
				if len(args) < 2 {
					return "Choose one other server member for your proposal.", nil
				}
				targetID = normalizeUserID(args[1])
				if targetID == "" || targetID == invocation.UserID || invocation.GuildMemberCheck == nil {
					return "Choose another current member of this server.", nil
				}
				member, err := invocation.GuildMemberCheck.IsGuildMember(ctx, invocation.GuildID, targetID)
				if err != nil || !member {
					return "I couldn't verify that member in this server.", nil
				}
			case "accept", "decline", "cancel":
				if len(args) != 1 {
					return "Use this action without a member argument.", nil
				}
			default:
				return "Choose `propose`, `accept`, `decline`, or `cancel`.", nil
			}
		} else if len(args) != 0 {
			return "Use divorce without extra arguments.", nil
		}
		item, found, duplicate, err := database.Relationship(ctx, invocation.GuildID, invocation.UserID, targetID, action, invocation.RequestID)
		if err != nil {
			return "I couldn't complete that relationship request. Check the current status and retry the same request if needed.", nil
		}
		if !found || item.ID == "" {
			return "There is no matching pending proposal or active relationship.", nil
		}
		if duplicate {
			return "That relationship request was already recorded.", nil
		}
		switch action {
		case "propose":
			return fmt.Sprintf("Your proposal has been sent to member `%s`. They must accept before it becomes active.", item.RecipientID), nil
		case "accept":
			return "The proposal was accepted. Your relationship is now active in this server.", nil
		case "decline":
			return "The proposal was declined. No relationship was created.", nil
		case "cancel":
			return "Your proposal was withdrawn.", nil
		case "divorce":
			return "The relationship has ended in this server.", nil
		default:
			return "I couldn't complete that relationship request.", nil
		}
	}
}

func relationshipPeer(item nekodbv1.RelationshipResult, userID string) string {
	if item.ProposerID == userID {
		return item.RecipientID
	}
	return item.ProposerID
}

// ReadinessDatabase optionally reports whether the authenticated store can
// serve normal operations. HealthDatabase remains the transport fallback for
// adapters that do not expose readiness.
type ReadinessDatabase interface{ Ready(context.Context) error }

// StorageStatsDatabase exposes only NekoDB's bounded operational counters.
type StorageStatsDatabase interface {
	Readiness(context.Context) (*nekodbv1.StorageStats, error)
}

func validStorageStats(stats *nekodbv1.StorageStats) bool {
	return stats != nil && stats.Ready && stats.MaxLiveKeys > 0 && stats.MaxReceipts > 0 && stats.MaxWALBytes > 0 &&
		stats.LiveKeys >= 0 && stats.LiveKeys <= stats.MaxLiveKeys &&
		stats.Receipts >= 0 && stats.Receipts <= stats.MaxReceipts &&
		stats.WALBytes >= 0 && stats.WALBytes <= stats.MaxWALBytes
}

func capacityPercent(current, maximum int64) float64 {
	if current < 0 || maximum <= 0 || current > maximum {
		return 0
	}
	return float64(current) * 100 / float64(maximum)
}

type EconomyDatabase interface {
	Daily(context.Context, string, string, string) (int64, int64, uint64, bool, error)
	Balance(context.Context, string, string) (int64, error)
}

// EconomyHistoryDatabase reads the caller's recent guild-scoped wallet ledger.
type EconomyHistoryDatabase interface {
	HistoryPage(context.Context, string, string, string, int) (catalog.EconomyHistoryPage, error)
}

// WalletAuditDatabase verifies one guild-scoped wallet without exposing ledger rows.
type WalletAuditDatabase interface {
	ReconcileWallet(context.Context, string, string) (nekodbv1.EconomyAudit, error)
}

// ProfileDatabase reads a consistent guild-scoped economy profile.
type ProfileDatabase interface {
	Profile(context.Context, string, string) (int64, uint64, error)
}

// FullProfileDatabase reads all fields exposed by NekoDB's consistent profile snapshot.
type FullProfileDatabase interface {
	FullProfile(context.Context, string, string) (nekodbv1.ProfileResult, error)
}

type TransferDatabase interface {
	Transfer(context.Context, string, string, string, int64, string) (int64, int64, bool, error)
}

// RobDatabase performs a durable, configured robbery attempt in NekoDB.
type RobDatabase interface {
	Rob(context.Context, string, string, string, string) (nekodbv1.RobResult, bool, error)
}

// CooldownRewardDatabase claims configured rewards with per-kind cooldowns.
type CooldownRewardDatabase interface {
	Reward(context.Context, string, string, string, string) (int64, int64, bool, error)
}

// GatheringRewardDatabase claims an idempotent configured fishing, mining, or crime outcome.
type GatheringRewardDatabase interface {
	GatheringReward(context.Context, string, string, string, string) (string, int64, int64, bool, error)
}

// SlotsDatabase performs a wager and durable replay lookup in NekoDB.
type SlotsDatabase interface {
	Slots(context.Context, string, string, int64, string) (nekodbv1.SlotsResult, bool, error)
}

// CoinflipDatabase performs a configured, idempotent wager in NekoDB.
type CoinflipDatabase interface {
	Coinflip(context.Context, string, string, string, int64, string) (nekodbv1.CoinflipResult, bool, error)
}

// RockPaperScissorsDatabase performs a configured, idempotent wager in NekoDB.
type RockPaperScissorsDatabase interface {
	RockPaperScissors(context.Context, string, string, string, int64, string) (nekodbv1.RockPaperScissorsResult, bool, error)
}

// CrateOpeningDatabase atomically consumes guild inventory crates in NekoDB.
type CrateOpeningDatabase interface {
	OpenCrates(context.Context, string, string, int64, string) (nekodbv1.CrateOpenResult, bool, error)
}

// ExperienceAwardDatabase records eligible message events with durable cooldowns.
type ExperienceAwardDatabase interface {
	Experience(context.Context, string, string, string) (int64, uint64, bool, error)
}

// CareerDatabase reads career progress and atomically applies career actions in NekoDB.
type CareerDatabase interface {
	Career(context.Context, string, string, string, string, string, string) (nekodbv1.CareerProfile, *nekodbv1.CareerResult, bool, error)
}

// ExperienceProfileDatabase reads a wallet, streak, XP total, and level consistently.
type ExperienceProfileDatabase interface {
	Progress(context.Context, string, string) (int64, uint64, int64, uint64, error)
}

// BankProgressDatabase returns one consistent economy profile including the guild bank.
type BankProgressDatabase interface {
	BankProgress(context.Context, string, string) (int64, int64, uint64, int64, uint64, error)
}

// BankDatabase moves a user's Neko Coins between their wallet and guild bank.
type BankDatabase interface {
	Bank(context.Context, string, string, string, int64, string) (int64, int64, bool, error)
}

// LoanDatabase delegates guild-scoped virtual credit to NekoDB's atomic ledger.
type LoanDatabase interface {
	Loan(context.Context, string, string, string, int64, string, string) (nekodbv1.LoanResult, bool, error)
}

// BountyDatabase delegates escrow-backed guild tasks to NekoDB's atomic economy ledger.
type BountyDatabase interface {
	Bounty(context.Context, string, string, string, string, string, int64, string, string) (nekodbv1.BountyResult, bool, error)
}

// GiveawayDatabase delegates Neko Coins escrow and random winner selection to NekoDB.
type GiveawayDatabase interface {
	Giveaway(context.Context, string, string, string, string, string, int64, string, string) (nekodbv1.GiveawayResult, bool, error)
}

// UpgradeDatabase delegates persistent work-upgrade purchases and status reads to NekoDB.
type UpgradeDatabase interface {
	Upgrade(context.Context, string, string, string, string, string) (nekodbv1.UpgradeResult, bool, error)
}

type CompanyDatabase interface {
	Company(context.Context, string, string, string, string, string, string) (nekodbv1.CompanyResult, bool, error)
}

// CompanyPortfolioDatabase exposes NekoDB's guild-scoped multi-company catalog.
// The legacy single-company interface remains separate and unmigrated.
type CompanyPortfolioDatabase interface {
	CompanyPortfolio(context.Context, string, string, string, string, string, string, string) (nekodbv1.CompanyPortfolioResult, bool, error)
}

type PropertyDatabase interface {
	Property(context.Context, string, string, string, string, string) (nekodbv1.PropertyResult, bool, error)
}

// PropertyPortfolioDatabase exposes the versioned multi-asset property catalog.
// Legacy PropertyDatabase remains available for existing single-property stores.
type PropertyPortfolioDatabase interface {
	PropertyPortfolio(context.Context, string, string, string, string, string, string) (nekodbv1.PropertyPortfolioResult, bool, error)
}

type MiningRigDatabase interface {
	MiningRig(context.Context, string, string, string, string, string) (nekodbv1.MiningRigResult, bool, error)
}

type PrestigeDatabase interface {
	Prestige(context.Context, string, string, string, string) (nekodbv1.PrestigeResult, bool, error)
}

// AchievementDatabase reads configured server milestones and durably claims
// one-time NekoCoin rewards through NekoDB.
type AchievementDatabase interface {
	Achievement(context.Context, string, string, string, string, string, string) (nekodbv1.AchievementsResult, bool, error)
}

func companyResponse(ctx context.Context, args []string, database CompanyDatabase) (string, error) {
	if len(args) < 1 {
		return "Choose `firma status`, `firma gründen <name>`, `firma rename <name>`, `firma upgrade`, or `firma collect`.", nil
	}
	invocation, valid := InvocationFromContext(ctx)
	if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
		return "Virtual companies are available only inside a server.", nil
	}
	action := strings.ToLower(args[0])
	switch action {
	case "gründen", "gruenden", "found":
		action = "found"
	case "status", "collect", "upgrade", "rename":
	default:
		return "Choose `firma status`, `firma gründen <name>`, `firma rename <name>`, `firma upgrade`, or `firma collect`.", nil
	}
	name := ""
	if action == "found" || action == "rename" {
		if len(args) < 2 || len(args) > 8 {
			return "Give your company a name of up to 48 characters.", nil
		}
		name = strings.TrimSpace(strings.Join(args[1:], " "))
		if utf8.RuneCountInString(name) > 48 || strings.ContainsAny(name, "\r\n\x00") {
			return "Company names must be at most 48 characters and fit on one line.", nil
		}
	} else if len(args) != 1 {
		return "That company action does not take extra details.", nil
	}
	key := ""
	if action != "status" {
		key = "company-" + invocation.RequestID
	}
	result, duplicate, err := database.Company(ctx, invocation.GuildID, invocation.UserID, action, name,
		invocation.RequestID, key)
	if err != nil {
		var remote interface{ ErrorCode() string }
		if errors.As(err, &remote) {
			switch remote.ErrorCode() {
			case "INSUFFICIENT_FUNDS":
				if action == "upgrade" {
					return "You need more Neko Coins for that company upgrade.", nil
				}
				return "You need more Neko Coins to found a company.", nil
			case "COMPANY_EXISTS":
				return "You already own a company in this server. Check it with `firma status`.", nil
			case "COMPANY_NOT_FOUND":
				return "You don't own a company here yet. Found one with `firma gründen <name>`.", nil
			case "COMPANY_NAME_UNCHANGED":
				return "That is already your company's name. Pick a different one if you want to rename it.", nil
			case "COMPANY_COOLDOWN":
				return "Your company has no new daily revenue ready to collect yet.", nil
			case "COMPANY_MAX_LEVEL":
				return "Your company has reached its configured upgrade limit.", nil
			case "COMMIT_UNKNOWN", "IDEMPOTENCY_CONFLICT":
				return "I couldn't confirm that company transaction. Check `firma status` before retrying it.", nil
			case "INVALID_REQUEST", "DISABLED", "NOT_FOUND":
				return "Virtual companies aren't configured for this server yet.", nil
			}
		}
		return "I couldn't reach the company service right now.", nil
	}
	if duplicate {
		return fmt.Sprintf("That company action is already recorded. **%s** is your company; your balance is %d Neko Coins.",
			neutralizeBountyMentions(result.Name), result.Balance), nil
	}
	switch action {
	case "found":
		return fmt.Sprintf("**%s** is officially yours! Founding cost: %d Neko Coins. You have %d left, and the first revenue collection is ready.",
			neutralizeBountyMentions(result.Name), result.FoundingCost, result.Balance), nil
	case "collect":
		return fmt.Sprintf("Your company brought in %d Neko Coins. Your balance is now %d; the next collection opens <t:%d:R>.",
			result.Revenue, result.Balance, result.NextCollectionAt.Unix()), nil
	case "upgrade":
		return fmt.Sprintf("Company upgrade complete: level %d. Daily revenue is now %d Neko Coins; the next level costs %d. Balance: %d Neko Coins.",
			result.Level, result.DailyRevenue, result.NextUpgradeCost, result.Balance), nil
	case "rename":
		return fmt.Sprintf("Your company has a new name: **%s**. Its level, revenue, and Neko Coins balance are unchanged.",
			neutralizeBountyMentions(result.Name)), nil
	default:
		message := fmt.Sprintf("**%s** · level %d · daily revenue %d Neko Coins · founded <t:%d:d> · balance %d Neko Coins · next collection <t:%d:R>.",
			neutralizeBountyMentions(result.Name), result.Level, result.DailyRevenue, result.FoundedAt.Unix(), result.Balance,
			result.NextCollectionAt.Unix())
		if result.NextUpgradeCost > 0 {
			message += fmt.Sprintf(" Next upgrade: %d Neko Coins.", result.NextUpgradeCost)
		}
		return message, nil
	}
}

func companyPortfolioResponse(ctx context.Context, args []string, database CompanyPortfolioDatabase) (string, error) {
	if len(args) == 0 {
		return "Choose `firmen katalog`, `firmen status [company_id]`, `firmen gründen <company_id> <name>`, `firmen rename <company_id> <name>`, `firmen collect <company_id>`, or `firmen upgrade <company_id>`.", nil
	}
	action := strings.ToLower(args[0])
	switch action {
	case "katalog":
		action = "catalog"
	case "gründen", "gruenden":
		action = "found"
	case "catalog", "status", "found", "rename", "collect", "upgrade":
	default:
		return "Choose `firmen katalog`, `firmen status [company_id]`, `firmen gründen <company_id> <name>`, `firmen rename <company_id> <name>`, `firmen collect <company_id>`, or `firmen upgrade <company_id>`.", nil
	}
	companyID, name := "", ""
	switch action {
	case "catalog":
		if len(args) != 1 {
			return "Use `firmen katalog` without extra details.", nil
		}
	case "status":
		if len(args) > 2 || len(args) == 2 && !catalogIDPattern.MatchString(args[1]) {
			return "Use a configured company ID shown by `firmen katalog`.", nil
		}
		if len(args) == 2 {
			companyID = args[1]
		}
	case "found", "rename":
		if len(args) < 3 || !catalogIDPattern.MatchString(args[1]) || len(args) > 10 {
			return "Choose a configured company ID and a name of at most 48 characters.", nil
		}
		companyID = args[1]
		name = strings.TrimSpace(strings.Join(args[2:], " "))
		if utf8.RuneCountInString(name) > 48 || name == "" || strings.ContainsAny(name, "\r\n\x00") || strings.IndexFunc(name, unicode.IsControl) >= 0 {
			return "Company names must be at most 48 characters and fit on one line.", nil
		}
	case "collect", "upgrade":
		if len(args) != 2 || !catalogIDPattern.MatchString(args[1]) {
			return "Choose an owned company ID shown by `firmen katalog`.", nil
		}
		companyID = args[1]
	}
	invocation, valid := InvocationFromContext(ctx)
	if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
		return "Virtual companies are available only inside a server.", nil
	}
	key := ""
	if action != "catalog" && action != "status" {
		key = "company-portfolio-" + invocation.RequestID
	}
	result, duplicate, err := database.CompanyPortfolio(ctx, invocation.GuildID, invocation.UserID, action,
		companyID, name, invocation.RequestID, key)
	if err != nil {
		var remote interface{ ErrorCode() string }
		if errors.As(err, &remote) {
			switch remote.ErrorCode() {
			case "COMPANY_LEGACY_CONFLICT":
				return "This server has an existing single-company record. NekoDB kept it unchanged; portfolio access needs an explicit migration or administrative resolution.", nil
			case "INSUFFICIENT_FUNDS":
				return "You need more Neko Coins for that company action.", nil
			case "COMPANY_EXISTS":
				return "You already own that company type in this server.", nil
			case "COMPANY_NOT_FOUND":
				return "You don't own that company here yet. Check `firmen katalog` for available types.", nil
			case "COMPANY_NAME_UNCHANGED":
				return "That is already this company's name.", nil
			case "COMPANY_COOLDOWN":
				return "That company has no new daily revenue ready to collect yet.", nil
			case "COMPANY_MAX_LEVEL":
				return "That company has reached its configured upgrade limit.", nil
			case "COMMIT_UNKNOWN", "IDEMPOTENCY_CONFLICT":
				return "I couldn't confirm that company transaction. Check `firmen status` before retrying it.", nil
			case "INVALID_REQUEST", "DISABLED", "NOT_FOUND":
				return "The multi-company catalog isn't configured for this server yet.", nil
			}
		}
		return "I couldn't reach the company service right now.", nil
	}
	if duplicate {
		return fmt.Sprintf("That company action is already recorded. Your balance is %d Neko Coins.", result.Balance), nil
	}
	switch action {
	case "found":
		return fmt.Sprintf("**%s** is yours. Founding cost: %d Neko Coins; balance: %d.",
			neutralizeBountyMentions(result.CompanyName), result.FoundingCost, result.Balance), nil
	case "rename":
		return fmt.Sprintf("Your **%s** company now goes by **%s**. Its purchased terms and balance are unchanged.",
			neutralizeBountyMentions(companyID), neutralizeBountyMentions(result.CompanyName)), nil
	case "collect":
		return fmt.Sprintf("**%s** brought in %d Neko Coins. Balance: %d; next collection <t:%d:R>.",
			neutralizeBountyMentions(companyID), result.Revenue, result.Balance, result.Assets[0].NextCollectionAt.Unix()), nil
	case "upgrade":
		return fmt.Sprintf("**%s** is now level %d. Upgrade cost: %d Neko Coins; balance: %d.",
			neutralizeBountyMentions(companyID), result.Assets[0].Level, result.UpgradeCost, result.Balance), nil
	default:
		var message strings.Builder
		message.WriteString(fmt.Sprintf("Company catalog · balance %d Neko Coins", result.Balance))
		for _, asset := range result.Assets {
			message.WriteString("\n• `")
			message.WriteString(asset.ID)
			message.WriteString("` ")
			message.WriteString(neutralizeBountyMentions(asset.Name))
			if asset.Owned {
				message.WriteString(fmt.Sprintf(" · **%s** · level %d · +%d/day", neutralizeBountyMentions(asset.CompanyName), asset.Level, asset.DailyRevenue))
				if !asset.NextCollectionAt.IsZero() {
					message.WriteString(fmt.Sprintf(" · next collection <t:%d:R>", asset.NextCollectionAt.Unix()))
				}
			} else {
				message.WriteString(fmt.Sprintf(" · %d to found · +%d/day", asset.FoundingCost, asset.DailyRevenue))
			}
		}
		return message.String(), nil
	}
}

func propertyResponse(ctx context.Context, args []string, database PropertyDatabase) (string, error) {
	portfolioDatabase, portfolioEnabled := database.(PropertyPortfolioDatabase)
	if len(args) == 0 || (args[0] != "status" && args[0] != "katalog" && args[0] != "kaufen" && args[0] != "buy" && args[0] != "collect") {
		return "Choose `immobilie status`, `immobilie katalog`, `immobilie kaufen [property_id]`, or `immobilie collect [property_id]`.", nil
	}
	action := args[0]
	if action == "kaufen" || action == "buy" {
		action = "buy"
	}
	portfolioAction := action == "katalog"
	if action == "katalog" {
		action = "status"
	}
	propertyID := ""
	if len(args) > 2 || len(args) == 2 && args[1] != "" && !catalogIDPattern.MatchString(args[1]) {
		return "Use a configured property ID shown by `immobilie katalog`.", nil
	}
	if len(args) == 2 && args[1] != "" {
		propertyID = args[1]
	}
	portfolioAction = portfolioAction || portfolioEnabled && propertyID != ""
	if !portfolioEnabled && len(args) != 1 {
		return "This server still uses the single-property format; no property ID is accepted.", nil
	}
	invocation, valid := InvocationFromContext(ctx)
	if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
		return "Virtual properties are available only inside a server.", nil
	}
	key := ""
	if action != "status" {
		key = "property-" + invocation.RequestID
	}
	if portfolioAction && portfolioEnabled {
		portfolioOperation := action
		if portfolioAction && propertyID == "" {
			portfolioOperation = "catalog"
		}
		result, duplicate, err := portfolioDatabase.PropertyPortfolio(ctx, invocation.GuildID, invocation.UserID,
			portfolioOperation, propertyID, invocation.RequestID, key)
		if err != nil {
			var remote interface{ ErrorCode() string }
			if errors.As(err, &remote) {
				switch remote.ErrorCode() {
				case "INSUFFICIENT_FUNDS":
					return "You need more Neko Coins to buy that property.", nil
				case "PROPERTY_OWNED":
					return "You already own that virtual property in this server.", nil
				case "PROPERTY_MISSING":
					return "You don't own that property here yet. Check `immobilie status` for the available catalog.", nil
				case "PROPERTY_COOLDOWN":
					return "That property has no new income ready to collect yet.", nil
				case "COMMIT_UNKNOWN", "IDEMPOTENCY_CONFLICT":
					return "I couldn't confirm that property transaction. Check `immobilie status` before retrying it.", nil
				case "INVALID_REQUEST", "DISABLED", "NOT_FOUND":
					return "The property portfolio isn't configured for this server yet, or NekoDB needs its portfolio update.", nil
				}
			}
			return "I couldn't reach the property service right now.", nil
		}
		if duplicate {
			return fmt.Sprintf("That property action is already recorded; your balance is %d Neko Coins.", result.Balance), nil
		}
		if action != "status" && len(result.Assets) != 1 {
			return "I couldn't confirm the property response. Check `immobilie katalog` before retrying it.", nil
		}
		switch action {
		case "buy":
			return fmt.Sprintf("**%s** acquired for %d Neko Coins. You have %d left, and its first collection is ready.",
				neutralizeBountyMentions(result.Assets[0].Name), result.PurchaseCost, result.Balance), nil
		case "collect":
			return fmt.Sprintf("**%s** earned %d Neko Coins. Your balance is %d; the next collection opens <t:%d:R>.",
				neutralizeBountyMentions(result.Assets[0].Name), result.Income, result.Balance, result.Assets[0].NextCollectionAt.Unix()), nil
		default:
			var message strings.Builder
			message.WriteString(fmt.Sprintf("Virtual properties · balance %d Neko Coins · use `status <id>` for collection time", result.Balance))
			for _, asset := range result.Assets {
				message.WriteString("\n• `")
				message.WriteString(asset.ID)
				message.WriteString("` ")
				name := neutralizeBountyMentions(asset.Name)
				if len(name) > 32 {
					name = name[:29] + "..."
				}
				message.WriteString(name)
				message.WriteString(" · ")
				if asset.Owned {
					message.WriteString(fmt.Sprintf("owned · +%d/day", asset.DailyIncome))
				} else {
					message.WriteString(fmt.Sprintf("%d to buy · +%d/day", asset.PurchaseCost, asset.DailyIncome))
				}
			}
			return message.String(), nil
		}
	}
	result, duplicate, err := database.Property(ctx, invocation.GuildID, invocation.UserID, action, invocation.RequestID, key)
	if err != nil {
		var remote interface{ ErrorCode() string }
		if errors.As(err, &remote) {
			switch remote.ErrorCode() {
			case "INSUFFICIENT_FUNDS":
				return "You need more Neko Coins to buy this property.", nil
			case "PROPERTY_OWNED":
				return "You already own a virtual property in this server.", nil
			case "PROPERTY_MISSING":
				return "You don't own a virtual property here yet. Use `immobilie kaufen` first.", nil
			case "PROPERTY_COOLDOWN":
				return "Your property has no new income ready to collect yet.", nil
			case "COMMIT_UNKNOWN", "IDEMPOTENCY_CONFLICT":
				return "I couldn't confirm that property transaction. Check `immobilie status` before retrying it.", nil
			case "INVALID_REQUEST", "DISABLED", "NOT_FOUND":
				return "Virtual properties aren't configured for this server yet.", nil
			}
		}
		return "I couldn't reach the property service right now.", nil
	}
	if duplicate {
		return fmt.Sprintf("That property action is already recorded; your balance is %d Neko Coins.", result.Balance), nil
	}
	switch action {
	case "buy":
		return fmt.Sprintf("Property acquired for %d Neko Coins. You have %d left, and its first income collection is ready.", result.PurchaseCost, result.Balance), nil
	case "collect":
		return fmt.Sprintf("Your property earned %d Neko Coins. Your balance is %d; the next collection opens <t:%d:R>.",
			result.Income, result.Balance, result.NextCollectionAt.Unix()), nil
	default:
		return fmt.Sprintf("Virtual property · purchased <t:%d:d> · balance %d Neko Coins · next income <t:%d:R>.",
			result.PurchasedAt.Unix(), result.Balance, result.NextCollectionAt.Unix()), nil
	}
}

func miningRigResponse(ctx context.Context, action string, database MiningRigDatabase) (string, error) {
	invocation, valid := InvocationFromContext(ctx)
	if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
		return "The virtual mining rig is available only inside a server.", nil
	}
	key := ""
	if action != "status" {
		key = "rig-" + invocation.RequestID
	}
	result, duplicate, err := database.MiningRig(ctx, invocation.GuildID, invocation.UserID, action, invocation.RequestID, key)
	if err != nil {
		var remote interface{ ErrorCode() string }
		if errors.As(err, &remote) {
			switch remote.ErrorCode() {
			case "INSUFFICIENT_FUNDS":
				if action == "power" {
					return "You need more Neko Coins to pay this rig's electricity bill.", nil
				}
				return "You need more Neko Coins to build that rig.", nil
			case "RIG_OWNED":
				return "You already own a virtual mining rig in this server.", nil
			case "RIG_MISSING":
				return "No rig is registered for you here yet. Build one with `/rig build`.", nil
			case "RIG_POWER_ACTIVE":
				return "That rig's current 24-hour power cycle is already paid. No extra charge was made.", nil
			case "RIG_POWER_NEEDED":
				return "Pay the rig's electricity bill with `/strom zahlen` before collecting production.", nil
			case "RIG_NOT_READY":
				return "The rig is still running its 24-hour cycle; no virtual asset was credited yet.", nil
			case "COMMIT_UNKNOWN", "IDEMPOTENCY_CONFLICT":
				return "I couldn't confirm that rig operation. Check `/rig status` before trying another action.", nil
			case "RIG_DEFINITION_CHANGED":
				return "This rig's configured virtual asset changed. An administrator needs to restore its original definition before it can continue.", nil
			case "INVALID_REQUEST", "DISABLED", "NOT_FOUND":
				return "Virtual mining rigs aren't configured for this server yet.", nil
			}
		}
		return "I couldn't reach the virtual mining service right now.", nil
	}
	if duplicate {
		return fmt.Sprintf("That rig action is already recorded. Your wallet has %d Neko Coins and your virtual %s balance is %d.",
			result.WalletBalance, result.AssetID, result.AssetBalance), nil
	}
	switch action {
	case "build":
		return fmt.Sprintf("Rig built for %d Neko Coins. Wallet: %d Neko Coins. It produces virtual %s only after a separately paid cycle.", result.Cost, result.WalletBalance, result.AssetID), nil
	case "power":
		return fmt.Sprintf("Electricity paid: %d Neko Coins. Production is ready <t:%d:R>. Your %s balance remains %d.",
			result.Cost, result.ProductionReadyAt.Unix(), result.AssetID, result.AssetBalance), nil
	case "collect":
		return fmt.Sprintf("The rig produced %d virtual %s. Your balance is %d %s; wallet remains %d Neko Coins.",
			result.Units, result.AssetID, result.AssetBalance, result.AssetID, result.WalletBalance), nil
	default:
		if result.PowerPaid {
			return fmt.Sprintf("Rig online · %d Neko Coins · %d virtual %s · powered until <t:%d:R>.",
				result.WalletBalance, result.AssetBalance, result.AssetID, result.ProductionReadyAt.Unix()), nil
		}
		return fmt.Sprintf("Rig idle · %d Neko Coins · %d virtual %s. Pay its next cycle with `/strom zahlen`.",
			result.WalletBalance, result.AssetBalance, result.AssetID), nil
	}
}

func prestigeResponse(ctx context.Context, database PrestigeDatabase) (string, error) {
	invocation, valid := InvocationFromContext(ctx)
	if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
		return "Prestige is available only inside a server.", nil
	}
	key := "prestige-" + invocation.RequestID
	result, duplicate, err := database.Prestige(ctx, invocation.GuildID, invocation.UserID, invocation.RequestID, key)
	if err != nil {
		var remote interface{ ErrorCode() string }
		if errors.As(err, &remote) {
			switch remote.ErrorCode() {
			case "PRESTIGE_LEVEL":
				return "Not there yet. Reach the configured level first; your XP, coins, and prestige count are unchanged.", nil
			case "COMMIT_UNKNOWN", "IDEMPOTENCY_CONFLICT":
				return "I couldn't confirm that prestige claim. Please check your profile before trying again.", nil
			case "INVALID_REQUEST", "DISABLED", "NOT_FOUND":
				return "Prestige isn't configured for this server yet.", nil
			}
		}
		return "I couldn't reach the prestige service right now; no success is being reported.", nil
	}
	if duplicate {
		return fmt.Sprintf("That claim was already recorded. Prestige %d is yours; no second reset was applied.", result.Prestige), nil
	}
	return fmt.Sprintf("New run, same troublemaker. Prestige %d is yours; your %d XP and level %d have been reset. Neko Coins and career progress stay untouched. 🖤",
		result.Prestige, result.PreviousExperience, result.PreviousLevel), nil
}

func upgradeResponse(ctx context.Context, args []string, database UpgradeDatabase) (string, error) {
	if len(args) != 1 || (args[0] != "status" && args[0] != "buy") {
		return "Choose `upgrade status` or `upgrade buy`.", nil
	}
	invocation, valid := InvocationFromContext(ctx)
	if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
		return "Work upgrades are available only inside a server.", nil
	}
	action := args[0]
	idempotencyKey := ""
	if action == "buy" {
		idempotencyKey = "upgrade-" + invocation.RequestID
	}
	result, duplicate, err := database.Upgrade(ctx, invocation.GuildID, invocation.UserID, action,
		invocation.RequestID, idempotencyKey)
	if err != nil {
		var remote interface{ ErrorCode() string }
		if errors.As(err, &remote) {
			switch remote.ErrorCode() {
			case "UPGRADE_MAX_LEVEL":
				return "Your work reward is already at its configured maximum. No coins were spent.", nil
			case "INSUFFICIENT_FUNDS":
				return "You need more Neko Coins before you can buy that work upgrade.", nil
			case "COMMIT_UNKNOWN", "IDEMPOTENCY_CONFLICT":
				return "I couldn't confirm that purchase. Check `upgrade status` before making another request.", nil
			case "INVALID_REQUEST", "DISABLED", "NOT_FOUND":
				return "Work upgrades aren't configured for this server yet.", nil
			}
		}
		if isTransactionConflict(err) {
			return "Your upgrade met a brief balance update conflict. Check the status before trying again.", nil
		}
		return "I couldn't reach the work-upgrade service right now.", nil
	}
	if action == "status" {
		if result.Level >= result.MaxLevel {
			return fmt.Sprintf("Your work upgrade is level %d/%d and has reached its limit. You have %d Neko Coins.",
				result.Level, result.MaxLevel, result.Balance), nil
		}
		return fmt.Sprintf("Your work upgrade is level %d/%d. The next level costs %d Neko Coins; your balance is %d. Each level adds %.2g%% to future work rewards.",
			result.Level, result.MaxLevel, result.NextCost, result.Balance, float64(result.BonusPerLevelBPS)/100), nil
	}
	if duplicate {
		return fmt.Sprintf("That upgrade purchase is already recorded: level %d/%d. Your balance is %d Neko Coins.",
			result.Level, result.MaxLevel, result.Balance), nil
	}
	return fmt.Sprintf("Work upgrade raised to level %d/%d for %d Neko Coins. Future work rewards gain %.2g%% per level; your balance is %d.",
		result.Level, result.MaxLevel, result.Cost, float64(result.BonusPerLevelBPS)/100, result.Balance), nil
}

func bountyFailure(err error) string {
	var remote interface{ ErrorCode() string }
	if errors.As(err, &remote) {
		switch remote.ErrorCode() {
		case "BOUNTY_NOT_FOUND":
			return "I couldn't find that bounty in this server."
		case "BOUNTY_NOT_OPEN":
			return "That bounty isn't in a state for this action."
		case "BOUNTY_FORBIDDEN":
			return "Only the bounty creator can review or cancel it."
		case "BOUNTY_SELF_CLAIM":
			return "You can't claim your own bounty. Give someone else a chance."
		case "BOUNTY_LIMIT_REACHED":
			return "This server has reached its current bounty or history limit."
		case "INSUFFICIENT_FUNDS":
			return "You don't have enough Neko Coins to escrow that reward."
		case "IDEMPOTENCY_CONFLICT":
			return "That request was already used for a different bounty action; nothing was repeated."
		case "TRANSACTION_CONFLICT":
			return "The bounty changed at the same time. Check its status before trying again."
		case "COMMIT_UNKNOWN":
			return "I couldn't confirm whether that action was saved. Check the bounty status before retrying."
		case "LIMIT_REACHED":
			return "That reward is outside this server's configured limit."
		}
	}
	return "I couldn't confirm that bounty action. Check its status before retrying."
}

func bountyResponse(ctx context.Context, args []string, database BountyDatabase) (string, error) {
	if len(args) == 0 {
		return "Choose `bounty create <amount> <task>`, `list`, `status <id>`, `claim <id>`, `approve <id>`, `decline <id>`, or `cancel <id>`. Rewards are escrowed when posted.", nil
	}
	action := strings.ToLower(args[0])
	var bountyID, description string
	var amount int64
	switch action {
	case "list":
		if len(args) != 1 {
			return "Use `bounty list` without extra arguments.", nil
		}
	case "create":
		if len(args) < 3 {
			return "Use `bounty create <amount> <task description>`; the reward is escrowed immediately.", nil
		}
		parsed, err := positiveMarketInteger(args[1], 0)
		if err != nil {
			return "The bounty reward must be a positive whole number of Neko Coins.", nil
		}
		amount, description = parsed, strings.Join(args[2:], " ")
	case "status", "claim", "approve", "decline", "cancel":
		if len(args) != 2 {
			return "Provide one bounty ID for that action.", nil
		}
		bountyID = args[1]
	default:
		return "Choose create, list, status, claim, approve, decline, or cancel.", nil
	}
	in, ok := InvocationFromContext(ctx)
	if !ok || !discordUserIDPattern.MatchString(in.GuildID) || !discordUserIDPattern.MatchString(in.UserID) || in.RequestID == "" {
		return "Bounties are available only in a server.", nil
	}
	key := "bounty-" + in.RequestID
	if action == "list" || action == "status" {
		key = ""
	}
	result, duplicate, err := database.Bounty(ctx, in.GuildID, in.UserID, action, bountyID, description, amount, in.RequestID, key)
	if err != nil {
		return bountyFailure(err), nil
	}
	if result.Action != action || result.GuildID != in.GuildID {
		return "NekoDB returned an incomplete bounty record; no successful result is assumed.", nil
	}
	if action == "list" {
		if len(result.Bounties) == 0 {
			return "There are no open bounties in this server yet.", nil
		}
		var lines []string
		for _, item := range result.Bounties {
			lines = append(lines, fmt.Sprintf("`%s` — %s · %d Neko Coins · %s", item.BountyID, neutralizeBountyMentions(item.Description), item.Reward, item.State))
		}
		return strings.Join(lines, "\n"), nil
	}
	if result.BountyID == "" || result.State == "" || result.Reward <= 0 {
		return "NekoDB returned an incomplete bounty record; no successful result is assumed.", nil
	}
	if duplicate {
		return fmt.Sprintf("That bounty action was already recorded. Bounty `%s` is %s.", result.BountyID, result.State), nil
	}
	switch action {
	case "create":
		return fmt.Sprintf("Bounty posted as `%s` for %d Neko Coins. The reward is safely escrowed while the task is open.", result.BountyID, result.Reward), nil
	case "status":
		return fmt.Sprintf("Bounty `%s`: %s — %d Neko Coins. %s", result.BountyID, result.State, result.Reward, neutralizeBountyMentions(result.Description)), nil
	case "claim":
		return fmt.Sprintf("You've claimed bounty `%s`. Its creator can approve or decline the task.", result.BountyID), nil
	case "approve":
		return fmt.Sprintf("Bounty `%s` approved; %d Neko Coins released to its claimant.", result.BountyID, result.Reward), nil
	case "decline":
		return fmt.Sprintf("Bounty `%s` reopened for another claim.", result.BountyID), nil
	case "cancel":
		return fmt.Sprintf("Bounty `%s` cancelled and its escrow returned to the creator.", result.BountyID), nil
	}
	return "I couldn't confirm that bounty action.", nil
}

func neutralizeBountyMentions(text string) string {
	return strings.ReplaceAll(text, "@", "@\u200b")
}

func giveawayFailure(err error) string {
	var remote interface{ ErrorCode() string }
	if errors.As(err, &remote) {
		switch remote.ErrorCode() {
		case "GIVEAWAY_NOT_FOUND":
			return "I couldn't find that giveaway in this server."
		case "GIVEAWAY_NOT_OPEN":
			return "That giveaway is already closed."
		case "GIVEAWAY_FORBIDDEN":
			return "Only the giveaway creator can close it."
		case "GIVEAWAY_ALREADY_ENTERED":
			return "You're already entered in that giveaway."
		case "GIVEAWAY_LIMIT_REACHED":
			return "This server has reached the giveaway or entry limit."
		case "INSUFFICIENT_FUNDS":
			return "You don't have enough Neko Coins to escrow that prize."
		case "IDEMPOTENCY_CONFLICT":
			return "That request was already used for a different giveaway action; nothing was repeated."
		case "TRANSACTION_CONFLICT":
			return "The giveaway changed at the same time. Check its status before trying again."
		case "COMMIT_UNKNOWN":
			return "I couldn't confirm whether that action was saved. Check the giveaway status before retrying."
		case "LIMIT_REACHED":
			return "That prize is outside this server's configured limit."
		}
	}
	return "I couldn't confirm that giveaway action. Check its status before retrying."
}

func giveawayResponse(ctx context.Context, args []string, database GiveawayDatabase) (string, error) {
	if len(args) == 0 {
		return "Choose `giveaway create <amount> <title>`, `list`, `status <id>`, `enter <id>`, `end <id>`, or `cancel <id>`. Prizes are Neko Coins held in escrow.", nil
	}
	action := strings.ToLower(args[0])
	var giveawayID, title string
	var amount int64
	switch action {
	case "list":
		if len(args) != 1 {
			return "Use `giveaway list` without extra arguments.", nil
		}
	case "create":
		if len(args) < 3 {
			return "Use `giveaway create <amount> <title>`; the prize is escrowed immediately.", nil
		}
		parsed, err := positiveMarketInteger(args[1], 1_000_000_000)
		if err != nil {
			return "The prize must be a positive whole number of Neko Coins.", nil
		}
		amount, title = parsed, strings.TrimSpace(strings.Join(args[2:], " "))
		if len(title) == 0 || len(title) > 160 {
			return "Give the giveaway a title between 1 and 160 bytes.", nil
		}
	case "status", "enter", "end", "cancel":
		if len(args) != 2 {
			return "Provide one giveaway ID for that action.", nil
		}
		giveawayID = args[1]
	default:
		return "Choose create, list, status, enter, end, or cancel.", nil
	}
	in, ok := InvocationFromContext(ctx)
	if !ok || !discordUserIDPattern.MatchString(in.GuildID) || !discordUserIDPattern.MatchString(in.UserID) || in.RequestID == "" {
		return "Giveaways are available only in a server.", nil
	}
	key := "giveaway-" + in.RequestID
	if action == "list" || action == "status" {
		key = ""
	}
	result, duplicate, err := database.Giveaway(ctx, in.GuildID, in.UserID, action, giveawayID, title, amount, in.RequestID, key)
	if err != nil {
		return giveawayFailure(err), nil
	}
	if result.Action != action || result.GuildID != in.GuildID {
		return "NekoDB returned an incomplete giveaway record; no successful result is assumed.", nil
	}
	if action == "list" {
		if len(result.Giveaways) == 0 {
			return "There are no open giveaways in this server right now.", nil
		}
		lines := make([]string, 0, len(result.Giveaways))
		for _, item := range result.Giveaways {
			lines = append(lines, fmt.Sprintf("`%s` — %s · %d Neko Coins · %d entries", item.GiveawayID,
				neutralizeBountyMentions(item.Title), item.Reward, item.Participants))
		}
		return strings.Join(lines, "\n"), nil
	}
	if result.GiveawayID == "" || result.State == "" || result.Reward <= 0 {
		return "NekoDB returned an incomplete giveaway record; no successful result is assumed.", nil
	}
	if duplicate {
		return fmt.Sprintf("That giveaway action is already recorded. Giveaway `%s` is %s.", result.GiveawayID, result.State), nil
	}
	switch action {
	case "create":
		return fmt.Sprintf("Giveaway `%s` is open for **%d Neko Coins**: %s. The prize is safely held in escrow.",
			result.GiveawayID, result.Reward, neutralizeBountyMentions(result.Title)), nil
	case "status":
		if result.WinnerID != "" {
			return fmt.Sprintf("Giveaway `%s`: %s · %d Neko Coins · %d entries · winner `%s`.", result.GiveawayID, result.State, result.Reward, result.Participants, result.WinnerID), nil
		}
		return fmt.Sprintf("Giveaway `%s`: %s · %d Neko Coins · %d entries — %s", result.GiveawayID, result.State, result.Reward, result.Participants,
			neutralizeBountyMentions(result.Title)), nil
	case "enter":
		return fmt.Sprintf("You're entered in giveaway `%s` with %d Neko Coins at stake. Good luck. 🖤", result.GiveawayID, result.Reward), nil
	case "end":
		if result.WinnerID == "" {
			return fmt.Sprintf("Giveaway `%s` closed with no entries; its escrowed prize was returned to the creator.", result.GiveawayID), nil
		}
		return fmt.Sprintf("Giveaway `%s` is complete. Winner: `%s` — **%d Neko Coins** transferred.", result.GiveawayID, result.WinnerID, result.Reward), nil
	case "cancel":
		return fmt.Sprintf("Giveaway `%s` was cancelled and its escrowed prize was returned to the creator.", result.GiveawayID), nil
	}
	return "I couldn't confirm that giveaway action.", nil
}

func loanFailure(err error) string {
	var remote interface{ ErrorCode() string }
	if errors.As(err, &remote) {
		switch remote.ErrorCode() {
		case "LOAN_OUTSTANDING":
			return "You already have an outstanding loan in Neko Coins. Repay it before borrowing again."
		case "LOAN_NOT_AVAILABLE":
			return "There is no outstanding loan to repay."
		case "INSUFFICIENT_FUNDS":
			return "Your wallet does not have enough Neko Coins for that repayment."
		case "IDEMPOTENCY_CONFLICT":
			return "That request ID was already used for a different loan action. Nothing was repeated."
		case "TRANSACTION_CONFLICT":
			return "Your loan balance changed at the same time. Please submit a new request."
		case "COMMIT_UNKNOWN":
			return "I couldn't confirm whether that loan action was recorded. Check your loan status before trying again."
		case "LIMIT_REACHED":
			return "That amount is outside this server's configured loan limit."
		}
	}
	return "I couldn't confirm that loan action. Please check your loan status before retrying."
}

func loanResponse(ctx context.Context, args []string, database LoanDatabase) (string, error) {
	if len(args) == 0 {
		return "Choose `kredit status`, `kredit borrow <amount>`, or `kredit repay <amount>`.", nil
	}
	action := args[0]
	amount := int64(0)
	if action == "borrow" || action == "repay" {
		if len(args) != 2 {
			return fmt.Sprintf("Use `kredit %s <positive whole-number amount>`.", action), nil
		}
		parsed, err := positiveMarketInteger(args[1], 0)
		if err != nil {
			return "Choose a positive whole-number amount of Neko Coins.", nil
		}
		amount = parsed
	} else if action != "status" || len(args) != 1 {
		return "Choose `kredit status`, `kredit borrow <amount>`, or `kredit repay <amount>`.", nil
	}
	invocation, valid := InvocationFromContext(ctx)
	if !valid || !discordUserIDPattern.MatchString(invocation.GuildID) || !discordUserIDPattern.MatchString(invocation.UserID) ||
		invocation.RequestID == "" || len(invocation.RequestID) > 110 {
		return "Virtual loans are available only inside a server.", nil
	}
	key := "loan-" + invocation.RequestID
	loan, duplicate, err := database.Loan(ctx, invocation.GuildID, invocation.UserID, action, amount,
		key, key)
	if err != nil {
		return loanFailure(err), nil
	}
	if loan.Action != action || loan.GuildID != invocation.GuildID || loan.UserID != invocation.UserID ||
		loan.DebtBalance < 0 || loan.WalletBalance < 0 {
		return "NekoDB returned an incomplete loan record; no successful result is assumed.", nil
	}
	if action == "status" {
		return fmt.Sprintf("Your loan status: %d Neko Coins owed, %d Neko Coins in your wallet.", loan.DebtBalance, loan.WalletBalance), nil
	}
	if duplicate {
		return fmt.Sprintf("That loan request was already recorded. You owe %d Neko Coins and have %d in your wallet.",
			loan.DebtBalance, loan.WalletBalance), nil
	}
	if action == "borrow" {
		return fmt.Sprintf("Loan recorded: %d Neko Coins added to your wallet, with a one-time fee of %d. You now owe %d and have %d in your wallet.",
			loan.Amount, loan.Fee, loan.DebtBalance, loan.WalletBalance), nil
	}
	return fmt.Sprintf("Repayment recorded: %d Neko Coins. You now owe %d and have %d in your wallet.",
		loan.Amount, loan.DebtBalance, loan.WalletBalance), nil
}

// ProfileTimezoneDatabase stores guild-scoped timezone preferences in NekoDB.
type ProfileTimezoneDatabase interface {
	ProfileTimezone(context.Context, string, string) (string, bool, error)
	SetProfileTimezone(context.Context, string, string, string, string) error
}

// ProfileBirthdayDatabase stores only an explicitly supplied month/day in the
// calling member's guild-scoped profile.
type ProfileBirthdayDatabase interface {
	ProfileBirthday(context.Context, string, string) (string, bool, error)
	SetProfileBirthday(context.Context, string, string, string, string) error
	ClearProfileBirthday(context.Context, string, string, string) error
}

func bankActionResponse(ctx context.Context, args []string, action string, bank BankDatabase) (string, error) {
	if len(args) != 1 {
		return "Provide one positive whole-number amount of Neko Coins.", nil
	}
	amount, parseErr := strconv.ParseInt(args[0], 10, 64)
	if parseErr != nil || amount <= 0 {
		return "The amount must be a positive whole number.", nil
	}
	invocation, valid := InvocationFromContext(ctx)
	if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
		return "The guild bank is available only in a server.", nil
	}
	wallet, balance, duplicate, err := bank.Bank(ctx, invocation.GuildID, invocation.UserID, action, amount, invocation.RequestID)
	var insufficient InsufficientFundsError
	if errors.As(err, &insufficient) && insufficient.IsInsufficientFunds() {
		if action == "deposit" {
			return "Your wallet does not have enough Neko Coins for that deposit.", nil
		}
		return "Your guild bank does not have enough Neko Coins for that withdrawal.", nil
	}
	if isTransactionConflict(err) {
		return "A balance update happened at the same time. Please retry; no bank transfer was recorded.", nil
	}
	if err != nil {
		slog.WarnContext(ctx, "NekoDB economy operation failed", "command", "bank", "action", action, "error_class", safeEconomyErrorClass(err))
		return "I couldn't confirm whether that bank transfer was recorded. Check your wallet and bank balances before trying again.", nil
	}
	if duplicate {
		return fmt.Sprintf("That %s was already recorded. Your wallet has %d and your bank has %d Neko Coins.", action, wallet, balance), nil
	}
	label := strings.ToUpper(action[:1]) + action[1:]
	return fmt.Sprintf("%s complete: %d Neko Coins. Your wallet has %d and your bank has %d.", label, amount, wallet, balance), nil
}

type unconfiguredExperience interface{ IsUnconfigured() bool }

// RoyalShopDatabase exposes catalog purchases and inventory reads backed by NekoDB.
type RoyalShopDatabase interface {
	Purchase(context.Context, string, string, string, string) (string, int64, int64, int64, bool, error)
	Inventory(context.Context, string, string) (map[string]int64, error)
}

// RefundDatabase reverses a user's own purchase using a distinct idempotency key.
type RefundDatabase interface {
	Refund(context.Context, string, string, string, string) (string, int64, int64, bool, error)
}

type purchaseNotFound interface{ IsPurchaseNotFound() bool }
type alreadyRefunded interface{ IsAlreadyRefunded() bool }

type CatalogDatabase interface {
	Catalog(context.Context, string, string, string) ([]catalog.Product, error)
}

// MarketplaceDatabase delegates guild-scoped player listings to NekoDB's
// escrow, wallet, inventory, and ledger transaction.
type MarketplaceDatabase interface {
	Marketplace(context.Context, string, string, string, string, string, string,
		int64, int64, string, string) (nekodbv1.CommandResult, error)
}

// StockMarketDatabase delegates the virtual market to NekoDB's atomic,
// guild-scoped wallet, share ledger, and idempotency receipts.
type StockMarketDatabase interface {
	StockMarket(context.Context, string, string, string, string, int64, string, string) (nekodbv1.CommandResult, error)
}

// CryptoDatabase delegates virtual-token operations to NekoDB's separate,
// guild-scoped holdings and NekoCoin ledger.
type CryptoDatabase interface {
	CryptoMarket(context.Context, string, string, string, string, int64, string, string) (nekodbv1.CommandResult, error)
}

// FashionCalendarDatabase reads the NekoDB-selected boutique collection for one guild.
type FashionCalendarDatabase interface {
	CurrentCollection(context.Context, string, string) (catalog.ActiveCollection, error)
}

// WardrobeDatabase reads and changes a user's guild-scoped cosmetic equipment.
type WardrobeDatabase interface {
	Wardrobe(context.Context, string, string) ([]catalog.WardrobeItem, error)
	SetWardrobeSlot(context.Context, string, string, string, string, string) (catalog.WardrobeItem, bool, error)
}

// WardrobePresetDatabase stores and applies bounded guild-scoped outfit presets.
type WardrobePresetDatabase interface {
	WardrobePresets(context.Context, string, string) ([]catalog.WardrobePreset, error)
	SaveWardrobePreset(context.Context, string, string, string, string) (bool, error)
	ApplyWardrobePreset(context.Context, string, string, string, string) ([]catalog.WardrobeItem, bool, error)
	DeleteWardrobePreset(context.Context, string, string, string, string) (bool, error)
}

// TransformationDatabase stores voluntary temporary cosmetic looks in NekoDB.
type TransformationDatabase interface {
	Transformation(context.Context, string, string, string, string, string) (catalog.Transformation, bool, bool, error)
}

type presetNotFound interface{ IsPresetNotFound() bool }

type itemNotOwned interface{ IsItemNotOwned() bool }
type itemEquipped interface{ IsItemEquipped() bool }

type InsufficientFundsError interface{ IsInsufficientFunds() bool }

type SoldOutError interface{ IsItemSoldOut() bool }

// CooldownError identifies an economy reward that is not yet claimable.
type CooldownError interface{ IsCooldown() bool }

func DefaultRegistry(database HealthDatabase) (*Registry, error) {
	registry := NewRegistry()
	registry.public = community.NewClient()
	registry.blackjack = NewBlackjackManager()
	registry.afk = NewAFKManager()
	registry.outbreak = NewOutbreakManager()
	if reminders, ok := database.(ReminderDatabase); ok {
		if err := registerReminderCommands(registry, reminders); err != nil {
			return nil, err
		}
	}
	if counter, ok := database.(CountingDatabase); ok {
		registry.counter = counter
		if err := registry.Register(Definition{Name: "counting", Description: "Check the shared counting channel progress.", Ephemeral: true,
			Handler: func(ctx context.Context, args []string) (string, error) {
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || len(args) != 0 {
					return "Use /counting in a server to check the shared count.", nil
				}
				value, exists, err := counter.CountingGet(ctx, invocation.GuildID)
				if err != nil || value < 0 || value == int64(^uint64(0)>>1) {
					return "I couldn't check the shared count right now.", nil
				}
				if !exists {
					value = 0
				}
				return fmt.Sprintf("The next number in the shared counting channel is **%d**.", value+1), nil
			}}); err != nil {
			return nil, err
		}
	}
	if tree, ok := database.(TreeWaterDatabase); ok {
		if err := registry.Register(Definition{Name: "wateratree", Description: "Add one watering to this server's shared tree counter.",
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 0 {
					return "Use wateratree without extra arguments.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "The shared tree can only be watered from a server message or interaction.", nil
				}
				count, duplicate, err := tree.WaterTreeCount(ctx, invocation.GuildID, invocation.RequestID)
				if err != nil || count < 1 {
					return "I couldn't record that watering right now.", nil
				}
				if duplicate {
					return fmt.Sprintf("Your watering was already counted. This server's tree has received %d waterings.", count), nil
				}
				return fmt.Sprintf("A little water for the server tree! It has now received %d waterings. 🌱", count), nil
			}}); err != nil {
			return nil, err
		}
	}
	if personaResponses, ok := database.(PersonaResponseDatabase); ok {
		registry.persona = personaResponses
	}
	if autoMod, ok := database.(AutoModExecutor); ok {
		if err := registry.RegisterAutoModCommands(autoMod); err != nil {
			return nil, err
		}
	}
	catalogDB, catalogAvailable := database.(CatalogDatabase)
	if calendar, ok := database.(FashionCalendarDatabase); ok {
		if err := registry.Register(Definition{Name: "collection", Description: "Show the active Neko Boutique collection.", Ephemeral: true,
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 0 {
					return "Use collection without extra arguments.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" {
					return "The active boutique collection is available inside a server.", nil
				}
				active, err := calendar.CurrentCollection(ctx, invocation.GuildID, invocation.UserID)
				if err != nil {
					return "I couldn't read the active boutique collection right now.", nil
				}
				var response strings.Builder
				fmt.Fprintf(&response, "Active Neko Boutique collection: **%s** (`%s`)\nLocal date: %s · %s",
					active.Name, active.CollectionID, active.LocalDate, active.TimeZone)
				if active.Season != "" || active.Segment != "" {
					response.WriteString("\n")
					if active.Season != "" {
						fmt.Fprintf(&response, "Season: %s", active.Season)
					}
					if active.Season != "" && active.Segment != "" {
						response.WriteString(" · ")
					}
					if active.Segment != "" {
						fmt.Fprintf(&response, "Time of day: %s", active.Segment)
					}
				}
				return response.String(), nil
			}}); err != nil {
			return nil, err
		}
	}
	if experience, ok := database.(ExperienceAwardDatabase); ok {
		registry.experience = func(ctx context.Context, guildID, userID, eventID string) error {
			_, _, _, err := experience.Experience(ctx, guildID, userID, eventID)
			return err
		}
	}
	if careers, ok := database.(CareerDatabase); ok {
		if err := registry.Register(Definition{Name: "career", Description: "View or advance your guild-scoped career.", Ephemeral: true,
			Options: []OptionDefinition{
				{Name: "action", Description: "View progress, select a career, or practice.", Type: OptionString, Required: true,
					Choices: []OptionChoice{{Name: "Profile", Value: "profile"}, {Name: "Select", Value: "select"}, {Name: "Practice", Value: "practice"}}},
				{Name: "career", Description: "Career path to select.", Type: OptionString,
					Choices: []OptionChoice{{Name: "Ballet", Value: "ballet"}, {Name: "Volleyball", Value: "volleyball"}, {Name: "Cheer", Value: "cheer"}}},
				{Name: "activity", Description: "Configured practice activity.", Type: OptionString,
					Choices: []OptionChoice{{Name: "Ballet class", Value: "class"}, {Name: "Royal showcase", Value: "showcase"},
						{Name: "Court practice", Value: "court-practice"}, {Name: "Squad practice", Value: "squad-practice"}}},
			}, Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) < 1 || len(args) > 3 {
					return "Use career with profile, select and a career, or practice and an activity.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" {
					return "Career progress is available only inside a server.", nil
				}
				careerCode, activity := "", ""
				if len(args) > 1 {
					careerCode = args[1]
				}
				if len(args) > 2 {
					activity = args[2]
				}
				switch args[0] {
				case "profile":
					if careerCode != "" || activity != "" {
						return "Use career profile without a path or activity.", nil
					}
				case "select":
					if (careerCode != "ballet" && careerCode != "volleyball" && careerCode != "cheer") || activity != "" {
						return "Choose ballet, volleyball, or cheer, without an activity.", nil
					}
				case "practice":
					if careerCode != "" || (activity != "class" && activity != "showcase" && activity != "court-practice" && activity != "squad-practice") {
						return "Choose a configured practice for your selected career.", nil
					}
				default:
					return "Choose profile, select, or practice.", nil
				}
				requestID := ""
				if args[0] != "profile" {
					requestID = invocation.RequestID
					if requestID == "" {
						return "I couldn't safely identify that update. Please try again from a Discord interaction.", nil
					}
				}
				profile, result, duplicate, err := careers.Career(ctx, invocation.GuildID, invocation.UserID,
					args[0], careerCode, activity, requestID)
				if err != nil {
					var cooldown CooldownError
					if errors.As(err, &cooldown) && cooldown.IsCooldown() {
						return "That practice is resting between sessions. Please try again when its cooldown ends.", nil
					}
					var unselected interface{ IsCareerNotSelected() bool }
					if errors.As(err, &unselected) && unselected.IsCareerNotSelected() {
						return "Choose a career path first with `career select <ballet|volleyball|cheer>`.", nil
					}
					var locked interface{ IsCareerActionLocked() bool }
					if errors.As(err, &locked) && locked.IsCareerActionLocked() {
						return "That practice is still locked. Check your career profile to see the level needed to unlock it.", nil
					}
					return "I couldn't confirm your career update. Please retry the same command once the database is available.", nil
				}
				switch args[0] {
				case "profile":
					var response strings.Builder
					if profile.SelectedCode == "" {
						response.WriteString("No career selected yet. Choose ballet, volleyball, or cheer to begin.\n")
					} else {
						fmt.Fprintf(&response, "Selected career: **%s**.\n", profile.SelectedCode)
					}
					for _, track := range profile.Careers {
						fmt.Fprintf(&response, "**%s** — level %d, %d XP%s\n", track.Name, track.Level, track.Experience,
							map[bool]string{true: " · selected", false: ""}[track.Selected])
						if track.Selected {
							for _, action := range track.Actions {
								if !action.Unlocked {
									fmt.Fprintf(&response, "• %s —", action.Name)
									if action.RequiredLevel > track.Level {
										fmt.Fprintf(&response, " reach level %d", action.RequiredLevel)
									}
									if action.RequiredItemID != "" && !action.ItemEquipped {
										fmt.Fprintf(&response, " equip %s", action.RequiredItemID)
									}
									for _, prerequisite := range action.MissingPrerequisites {
										fmt.Fprintf(&response, " complete %s in %s", prerequisite.ActionCode, prerequisite.CareerCode)
									}
									response.WriteByte('\n')
								}
							}
						}
					}
					return strings.TrimSpace(response.String()), nil
				case "select":
					if result == nil {
						return "I couldn't confirm that career selection.", nil
					}
					if duplicate {
						return fmt.Sprintf("Your **%s** career selection was already recorded.", result.CareerName), nil
					}
					return fmt.Sprintf("Your **%s** career is now selected. Practice regularly to earn career XP and Neko Coins.", result.CareerName), nil
				case "practice":
					if result == nil {
						return "I couldn't confirm that practice session.", nil
					}
					if duplicate {
						return fmt.Sprintf("That practice was already recorded: +%d XP and +%d Neko Coins. Wallet: %d.",
							result.ExperienceAwarded, result.Reward, result.Balance), nil
					}
					return fmt.Sprintf("Practice recorded for **%s**: +%d XP and +%d Neko Coins. Wallet: %d. Career level: %d.",
						result.CareerName, result.ExperienceAwarded, result.Reward, result.Balance, result.Level), nil
				default:
					return "Choose profile, select, or practice.", nil
				}
			}}); err != nil {
			return nil, err
		}
	}
	if err := registry.Register(Definition{Name: "ping", Description: "Check Neko-Tori and Discord gateway latency.", Handler: func(ctx context.Context, args []string) (string, error) {
		if len(args) != 0 {
			return "Use ping without extra arguments.", nil
		}
		invocation, ok := InvocationFromContext(ctx)
		if !ok || invocation.GatewayLatency <= 0 {
			return "Pong! Neko-Tori is responding. Discord gateway latency is not available yet.", nil
		}
		return fmt.Sprintf("Pong! Neko-Tori is responding. Discord gateway latency: %d ms.", invocation.GatewayLatency.Milliseconds()), nil
	}}); err != nil {
		return nil, err
	}
	coinflipDatabase, coinflipAvailable := database.(CoinflipDatabase)
	if err := registry.Register(Definition{Name: "coinflip", Description: "Flip a coin for fun or wager configured Neko Coins.",
		Options: []OptionDefinition{{Name: "choice", Description: "Heads or tails.", Type: OptionString,
			Choices: []OptionChoice{{Name: "Heads", Value: "heads"}, {Name: "Tails", Value: "tails"}}},
			{Name: "bet", Description: "Optional positive whole-number Neko Coins wager.", Type: OptionString}},
		Handler: func(ctx context.Context, args []string) (string, error) {
			// Discord may provide both optional slash-command values as empty strings
			// when neither option was selected. Treat that exactly like a free flip.
			if len(args) == 2 && strings.TrimSpace(args[0]) == "" && strings.TrimSpace(args[1]) == "" {
				args = nil
			}
			if len(args) == 0 {
				result, err := secureChoice(2)
				if err != nil {
					return "I couldn't flip the coin just now. Please try again.", nil
				}
				return []string{"Heads!", "Tails!"}[result], nil
			}
			if len(args) != 2 || (args[0] != "heads" && args[0] != "tails") {
				return "Use coinflip with both a choice and wager, such as `nya!coinflip heads 25`; omit both for a free flip.", nil
			}
			bet, err := strconv.ParseInt(args[1], 10, 64)
			if err != nil || bet < 1 || bet > 1_000_000_000 {
				return "Choose a wager from 1 to 1,000,000,000 Neko Coins.", nil
			}
			if !coinflipAvailable {
				return "NekoDB wagered coinflips are not configured here. No coins were changed.", nil
			}
			invocation, valid := InvocationFromContext(ctx)
			if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
				return "Wagered coinflips are available only in a server interaction with a valid request ID.", nil
			}
			flip, duplicate, err := coinflipDatabase.Coinflip(ctx, invocation.GuildID, invocation.UserID, args[0], bet, invocation.RequestID)
			var cooldown CooldownError
			switch {
			case errors.As(err, &cooldown) && cooldown.IsCooldown():
				return "That coin has already been tossed recently. Give the next flip a little time.", nil
			case isInsufficientFunds(err) || isRemoteErrorCode(err, "INSUFFICIENT_FUNDS"):
				return "Your Neko Coins wallet does not cover that wager. No coins were changed.", nil
			case isRemoteErrorCode(err, "LIMIT_EXCEEDED") || isRemoteErrorCode(err, "INVALID_REQUEST"):
				return "That wager is outside this server's configured limit. No coins were changed.", nil
			case isRemoteErrorCode(err, "NOT_FOUND") || isRemoteErrorCode(err, "DISABLED"):
				return "NekoDB coinflip wagers are not enabled for this server. No coins were changed.", nil
			case isIdempotencyConflict(err):
				return "That interaction ID was already used for a different coinflip. No new wager was made.", nil
			case isTransactionConflict(err):
				return "The coinflip met a brief database update conflict. Retry the same interaction; no new wager was recorded.", nil
			case isRemoteErrorCode(err, "COMMIT_UNKNOWN"):
				return "NekoDB could not confirm whether that coinflip committed. Please do not place another wager until this interaction is reconciled.", nil
			case err != nil:
				return "I couldn't complete that coinflip. Your wallet changes only if NekoDB confirms the recorded result.", nil
			}
			if flip.Choice != args[0] || flip.Bet != bet || flip.Won != (flip.Outcome == flip.Choice) ||
				flip.Payout != map[bool]int64{true: 2 * bet, false: 0}[flip.Won] || flip.Net != flip.Payout-bet {
				return "NekoDB returned a result I couldn't verify. Please contact an administrator before retrying.", nil
			}
			label := "lost"
			if flip.Won {
				label = "won"
			}
			prefix := ""
			if duplicate {
				prefix = "That saved coinflip is being shown again. "
			}
			return fmt.Sprintf("%sThe coin landed on **%s**: you %s. Wager: %d Neko Coins; payout: %d; net: %+d; wallet: %d.",
				prefix, flip.Outcome, label, flip.Bet, flip.Payout, flip.Net, flip.Balance), nil
		}}); err != nil {
		return nil, err
	}
	rpsDatabase, rpsAvailable := database.(RockPaperScissorsDatabase)
	if err := registry.Register(Definition{Name: "rockpaperscissors", Description: "Play rock, paper, scissors with an optional Neko Coins wager.", Ephemeral: true,
		Options: []OptionDefinition{{Name: "choice", Description: "Your move.", Type: OptionString, Required: true,
			Choices: []OptionChoice{{Name: "Rock", Value: "rock"}, {Name: "Paper", Value: "paper"}, {Name: "Scissors", Value: "scissors"}}},
			{Name: "bet", Description: "Optional Neko Coins wager; a tie returns it.", Type: OptionString}},
		Handler: func(ctx context.Context, args []string) (string, error) {
			// Discord preserves the positional option slot when the optional wager
			// is omitted. Treat that payload as the documented free game.
			if len(args) == 2 && strings.TrimSpace(args[1]) == "" {
				args = args[:1]
			}
			if (len(args) != 1 && len(args) != 2) || (args[0] != "rock" && args[0] != "paper" && args[0] != "scissors") {
				return "Choose rock, paper, or scissors, then optionally add a Neko Coins wager.", nil
			}
			if len(args) == 1 {
				moves := []string{"rock", "paper", "scissors"}
				result, err := secureChoice(len(moves))
				if err != nil {
					return "I couldn't choose a move just now. Please try again.", nil
				}
				botMove := moves[result]
				if args[0] == botMove {
					return "We both chose " + botMove + ". It's a draw!", nil
				}
				if (args[0] == "rock" && botMove == "scissors") || (args[0] == "paper" && botMove == "rock") ||
					(args[0] == "scissors" && botMove == "paper") {
					return "You chose " + args[0] + "; I chose " + botMove + ". You win this round!", nil
				}
				return "You chose " + args[0] + "; I chose " + botMove + ". I win this round!", nil
			}
			bet, err := strconv.ParseInt(args[1], 10, 64)
			if err != nil || bet < 1 || bet > 1_000_000_000 {
				return "Choose a wager from 1 to 1,000,000,000 Neko Coins.", nil
			}
			if !rpsAvailable {
				return "NekoDB wagers for rock, paper, scissors are not configured here. No coins were changed.", nil
			}
			invocation, valid := InvocationFromContext(ctx)
			if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
				return "Wagered rounds are available only in a server interaction with a valid request ID.", nil
			}
			played, duplicate, err := rpsDatabase.RockPaperScissors(ctx, invocation.GuildID, invocation.UserID,
				args[0], bet, invocation.RequestID)
			var cooldown CooldownError
			switch {
			case errors.As(err, &cooldown) && cooldown.IsCooldown():
				return "That round was played just now. Let things settle before wagering again.", nil
			case isInsufficientFunds(err) || isRemoteErrorCode(err, "INSUFFICIENT_FUNDS"):
				return "Your Neko Coins wallet does not cover that wager. No coins were changed.", nil
			case isRemoteErrorCode(err, "LIMIT_EXCEEDED") || isRemoteErrorCode(err, "INVALID_REQUEST"):
				return "That wager is outside this server's configured limit. No coins were changed.", nil
			case isRemoteErrorCode(err, "NOT_FOUND") || isRemoteErrorCode(err, "DISABLED"):
				return "NekoDB rock, paper, scissors wagers are not enabled for this server. No coins were changed.", nil
			case isIdempotencyConflict(err):
				return "That interaction ID was already used for a different round. No new wager was made.", nil
			case isTransactionConflict(err):
				return "The round met a brief database update conflict. Retry the same interaction; no new wager was recorded.", nil
			case isRemoteErrorCode(err, "COMMIT_UNKNOWN"):
				return "NekoDB could not confirm whether that wager committed. Please do not place another wager until this interaction is reconciled.", nil
			case err != nil:
				return "I couldn't complete that round. Your wallet changes only if NekoDB confirms the recorded result.", nil
			}
			tie := played.Choice == played.Outcome
			won := !tie && ((played.Choice == "rock" && played.Outcome == "scissors") ||
				(played.Choice == "paper" && played.Outcome == "rock") || (played.Choice == "scissors" && played.Outcome == "paper"))
			payout := int64(0)
			if tie {
				payout = bet
			} else if won {
				payout = 2 * bet
			}
			if played.GuildID != invocation.GuildID || played.UserID != invocation.UserID || played.Choice != args[0] ||
				played.Bet != bet || played.Tie != tie || played.Won != won || played.Payout != payout ||
				played.Net != payout-bet || played.Balance < 0 || played.PlayedAt.IsZero() {
				return "NekoDB returned a result I couldn't verify. Please contact an administrator before retrying.", nil
			}
			outcome := "lost"
			if played.Tie {
				outcome = "tied"
			} else if played.Won {
				outcome = "won"
			}
			prefix := ""
			if duplicate {
				prefix = "That saved round is being shown again. "
			}
			return fmt.Sprintf("%sYou chose **%s**; I chose **%s**. You %s. Wager: %d Neko Coins; payout: %d; net: %+d; wallet: %d.",
				prefix, played.Choice, played.Outcome, outcome, played.Bet, played.Payout, played.Net, played.Balance), nil
		}}); err != nil {
		return nil, err
	}
	if err := registry.Register(Definition{Name: "8ball", Description: "Ask the Neko 8-ball a question for fun.", Ephemeral: true,
		Options: []OptionDefinition{{Name: "question", Description: "Ask a short question.", Type: OptionString, Required: true}},
		Handler: func(_ context.Context, args []string) (string, error) {
			if len(args) == 0 || len(strings.TrimSpace(strings.Join(args, " "))) > 500 {
				return "Ask one short question of up to 500 characters.", nil
			}
			answers := []string{"The signs look promising.", "Maybe… if you're quick.", "Try again when the stars settle.", "I wouldn't count on it.", "Absolutely. Don't make me say it twice.", "The answer is hiding in plain sight."}
			result, err := secureChoice(len(answers))
			if err != nil {
				return "The 8-ball is being uncooperative. Ask again in a moment.", nil
			}
			return answers[result], nil
		}}); err != nil {
		return nil, err
	}
	if err := registry.Register(Definition{Name: "wikipedia", Description: "Search English Wikipedia for an article.", Ephemeral: true,
		Options: []OptionDefinition{{Name: "query", Description: "Article topic to search for.", Type: OptionString, Required: true}},
		EmbedHandler: func(ctx context.Context, args []string) (EmbedResponse, error) {
			if len(args) == 0 || len(strings.Join(args, " ")) > 160 {
				return EmbedResponse{Title: "Wikipedia", Description: "Provide a search of up to 160 characters.", Color: 0x7B4B94}, nil
			}
			article, err := registry.public.WikipediaSearch(ctx, strings.Join(args, " "))
			if errors.Is(err, community.ErrNotFound) {
				return EmbedResponse{Title: "Wikipedia", Description: "I couldn't find a matching article.", Color: 0x7B4B94}, nil
			}
			if errors.Is(err, community.ErrRateLimited) {
				return EmbedResponse{Title: "Wikipedia", Description: "Search is temporarily rate-limited. Try again shortly.", Color: 0x7B4B94}, nil
			}
			if err != nil {
				return EmbedResponse{Title: "Wikipedia", Description: "I couldn't reach Wikipedia just now.", Color: 0x7B4B94}, nil
			}
			description := article.Summary
			if description == "" {
				description = "Open the article to read more."
			}
			return EmbedResponse{Title: article.Title, Description: description, Color: 0x7B4B94,
				Fields: []EmbedField{{Name: "Article", Value: article.URL}}}, nil
		}}); err != nil {
		return nil, err
	}
	if _, ok := registry.public.(community.FandomLookup); ok {
		if err := registry.Register(Definition{Name: "fandoms", Description: "Search one Fandom wiki for an article.", Ephemeral: true,
			Options: []OptionDefinition{
				{Name: "wiki", Description: "Wiki subdomain, such as zelda.fandom.com.", Type: OptionString, Required: true},
				{Name: "query", Description: "Article topic to search for.", Type: OptionString, Required: true},
			},
			EmbedHandler: func(ctx context.Context, args []string) (EmbedResponse, error) {
				if len(args) < 2 {
					return EmbedResponse{Title: "Fandom search", Description: "Provide a Fandom wiki subdomain and a search of up to 160 characters.", Color: 0x7B4B94}, nil
				}
				fandoms, ok := registry.public.(community.FandomLookup)
				if !ok {
					return EmbedResponse{Title: "Fandom search", Description: "Fandom search is unavailable right now.", Color: 0x7B4B94}, nil
				}
				article, err := fandoms.FandomSearch(ctx, args[0], strings.Join(args[1:], " "))
				switch {
				case errors.Is(err, community.ErrInvalidQuery):
					return EmbedResponse{Title: "Fandom search", Description: "Use a wiki hosted on a `*.fandom.com` subdomain and a search of up to 160 characters.", Color: 0x7B4B94}, nil
				case errors.Is(err, community.ErrNotFound):
					return EmbedResponse{Title: "Fandom search", Description: "I couldn't find a matching article in that wiki.", Color: 0x7B4B94}, nil
				case errors.Is(err, community.ErrRateLimited):
					return EmbedResponse{Title: "Fandom search", Description: "That wiki is temporarily rate-limiting searches. Try again shortly.", Color: 0x7B4B94}, nil
				case err != nil:
					return EmbedResponse{Title: "Fandom search", Description: "I couldn't reach that wiki just now.", Color: 0x7B4B94}, nil
				}
				description := article.Summary
				if description == "" {
					description = "Open the article to read more."
				}
				return EmbedResponse{Title: article.Title, Description: description, Color: 0x7B4B94,
					Fields: []EmbedField{{Name: "Fandom article", Value: article.URL}}}, nil
			}}); err != nil {
			return nil, err
		}
	}
	if err := registry.Register(Definition{Name: "github", Description: "View public GitHub repository information.", Ephemeral: true,
		Options: []OptionDefinition{{Name: "repository", Description: "Public repository in owner/name form.", Type: OptionString, Required: true}},
		EmbedHandler: func(ctx context.Context, args []string) (EmbedResponse, error) {
			if len(args) != 1 {
				return EmbedResponse{Title: "GitHub", Description: "Provide a repository as owner/name.", Color: 0x7B4B94}, nil
			}
			repository, err := registry.public.GitHubRepository(ctx, args[0])
			if errors.Is(err, community.ErrInvalidQuery) {
				return EmbedResponse{Title: "GitHub", Description: "Use a repository name in owner/name form.", Color: 0x7B4B94}, nil
			}
			if errors.Is(err, community.ErrNotFound) {
				return EmbedResponse{Title: "GitHub", Description: "That public repository wasn't found.", Color: 0x7B4B94}, nil
			}
			if errors.Is(err, community.ErrRateLimited) {
				return EmbedResponse{Title: "GitHub", Description: "GitHub is temporarily rate-limiting this lookup. Try again shortly.", Color: 0x7B4B94}, nil
			}
			if err != nil {
				return EmbedResponse{Title: "GitHub", Description: "I couldn't reach GitHub just now.", Color: 0x7B4B94}, nil
			}
			fields := []EmbedField{{Name: "Repository", Value: repository.URL},
				{Name: "Stars", Value: fmt.Sprint(repository.Stars), Inline: true},
				{Name: "Forks", Value: fmt.Sprint(repository.Forks), Inline: true},
				{Name: "Open issues", Value: fmt.Sprint(repository.OpenIssues), Inline: true}}
			if repository.DefaultBranch != "" {
				fields = append(fields, EmbedField{Name: "Default branch", Value: repository.DefaultBranch, Inline: true})
			}
			description := repository.Description
			if description == "" {
				description = "A public project from the GitHub shelves."
			}
			return EmbedResponse{Title: repository.FullName, Description: description, Color: 0x7B4B94, Fields: fields}, nil
		}}); err != nil {
		return nil, err
	}
	if err := registry.Register(Definition{Name: "color", Description: "Preview a hexadecimal color.", Ephemeral: true,
		Options: []OptionDefinition{{Name: "hex", Description: "A six-digit color, with or without #.", Type: OptionString, Required: true}},
		EmbedHandler: func(_ context.Context, args []string) (EmbedResponse, error) {
			if len(args) != 1 {
				return EmbedResponse{Title: "Color preview", Description: "Provide a six-digit hex color such as #B84A76.", Color: 0x7B4B94}, nil
			}
			value := strings.TrimPrefix(strings.TrimSpace(args[0]), "#")
			if len(value) != 6 {
				return EmbedResponse{Title: "Color preview", Description: "Use exactly six hexadecimal digits, such as #B84A76.", Color: 0x7B4B94}, nil
			}
			parsed, err := strconv.ParseUint(value, 16, 24)
			if err != nil {
				return EmbedResponse{Title: "Color preview", Description: "Use exactly six hexadecimal digits, such as #B84A76.", Color: 0x7B4B94}, nil
			}
			hex := strings.ToUpper(value)
			return EmbedResponse{Title: "Your color", Description: "Preview: #" + hex, Color: int(parsed)}, nil
		}}); err != nil {
		return nil, err
	}
	if err := registry.Register(Definition{Name: "questionoftheday", Description: "Share today's community question.",
		EmbedHandler: func(_ context.Context, args []string) (EmbedResponse, error) {
			if len(args) != 0 {
				return EmbedResponse{Title: "Question of the Day", Description: "Use this command without extra arguments.", Color: 0x7B4B94}, nil
			}
			return EmbedResponse{Title: "Question of the Day", Description: questionForUTCDate(time.Now()) + "\n\nShare your answer with the server!", Color: 0x7B4B94}, nil
		}}); err != nil {
		return nil, err
	}
	if err := registry.Register(Definition{Name: "trivia", Description: "Answer today's no-stakes trivia question.",
		Options: []OptionDefinition{{Name: "answer", Description: "Your choice: A, B, C, or D.", Type: OptionString}},
		EmbedHandler: func(_ context.Context, args []string) (EmbedResponse, error) {
			question := triviaForUTCDate(time.Now())
			if len(args) == 0 {
				return renderTriviaQuestion(question), nil
			}
			answer, valid := 0, false
			if len(args) == 1 {
				answer, valid = parseTriviaAnswer(args[0])
			}
			if !valid {
				return EmbedResponse{Title: "Daily Trivia", Description: "Choose one answer: A, B, C, or D. No Neko Coins are involved.", Color: 0x7B4B94}, nil
			}
			if answer == question.answer {
				return EmbedResponse{Title: "Daily Trivia", Description: "Correct! **" + question.choices[question.answer] + "** is right. New question at 00:00 UTC.", Color: 0x7B4B94}, nil
			}
			return EmbedResponse{Title: "Daily Trivia", Description: "Not quite — the answer is **" + question.choices[question.answer] + "**. New question at 00:00 UTC.", Color: 0x7B4B94}, nil
		}}); err != nil {
		return nil, err
	}
	if err := registry.Register(Definition{Name: "blackjack", Description: "Play a no-stakes blackjack hand.",
		Options: []OptionDefinition{{Name: "action", Description: "Deal, hit, or stand.", Type: OptionString,
			Choices: []OptionChoice{{Name: "Deal", Value: "deal"}, {Name: "Hit", Value: "hit"}, {Name: "Stand", Value: "stand"}}}},
		Handler: func(ctx context.Context, args []string) (string, error) {
			invocation, ok := InvocationFromContext(ctx)
			if !ok || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
				return "Blackjack is available in a server. Please try again from a server channel.", nil
			}
			if len(args) != 1 {
				return "Choose deal, hit, or stand. This game has no Neko Coin stakes.", nil
			}
			return registry.blackjack.Play(invocation.GuildID, invocation.UserID, invocation.RequestID, args[0]), nil
		}}); err != nil {
		return nil, err
	}
	if err := registry.Register(Definition{Name: "afk", Description: "Set a temporary away status for this server.", Ephemeral: true,
		Options: []OptionDefinition{{Name: "reason", Description: "Optional short away note (up to 120 characters).", Type: OptionString}},
		Handler: func(ctx context.Context, args []string) (string, error) {
			invocation, ok := InvocationFromContext(ctx)
			if !ok || invocation.GuildID == "" || invocation.UserID == "" {
				return "Set an away status from inside a server, with an optional short reason.", nil
			}
			reason := ""
			if len(args) > 0 {
				reason = strings.Join(args, " ")
			}
			if !registry.afk.Set(invocation.GuildID, invocation.UserID, reason) {
				return "I couldn't set that away status. Please use a note of at most 120 characters.", nil
			}
			return "Your away status is set for this server. It will clear when you next send a regular message, or expire after 24 hours.", nil
		}}); err != nil {
		return nil, err
	}
	if err := registry.Register(Definition{Name: "outbreak", Description: "Choose a no-stakes action in a one-shot outbreak scenario.", Ephemeral: true,
		Options: []OptionDefinition{{Name: "action", Description: "Choose how you respond.", Type: OptionString, Required: true,
			Choices: []OptionChoice{{Name: "Shelter", Value: "shelter"}, {Name: "Supply run", Value: "supply-run"}, {Name: "Rescue", Value: "rescue"}}}},
		Handler: func(ctx context.Context, args []string) (string, error) {
			invocation, ok := InvocationFromContext(ctx)
			if !ok || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
				return "The outbreak scenario is available inside a server. Please try again from a server channel.", nil
			}
			if len(args) != 1 {
				return "Choose shelter, supply-run, or rescue. This one-shot scenario has no Neko Coin stakes.", nil
			}
			return registry.outbreak.Resolve(invocation.GuildID, invocation.UserID, invocation.RequestID, args[0]), nil
		}}); err != nil {
		return nil, err
	}
	if err := registry.Register(Definition{Name: "suggestion", Description: "Send an idea to this server's configured suggestion channel.", Ephemeral: true,
		Options: []OptionDefinition{{Name: "idea", Description: "A concise idea of up to 1,500 characters.", Type: OptionString, Required: true}},
		Handler: func(ctx context.Context, args []string) (string, error) {
			invocation, ok := InvocationFromContext(ctx)
			if !ok || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
				return "Suggestions can be submitted only from a server interaction.", nil
			}
			idea := strings.TrimSpace(strings.Join(args, " "))
			if utf8.RuneCountInString(idea) < 8 || utf8.RuneCountInString(idea) > 1500 {
				return "Write a suggestion between 8 and 1,500 characters.", nil
			}
			if registry.suggestion == nil {
				return "Suggestions are not configured for this server yet.", nil
			}
			if err := registry.suggestion.PublishSuggestion(ctx, invocation, idea); err != nil {
				if errors.Is(err, ErrSuggestionCooldown) {
					return "One suggestion at a time, please — wait a minute before sending another.", nil
				}
				return "I couldn't confirm delivery. Please check with a moderator before submitting it again.", nil
			}
			return "Thanks for the idea — I've sent it to this server's configured suggestion channel.", nil
		}}); err != nil {
		return nil, err
	}
	if socialDB, ok := database.(SocialDatabase); ok {
		if err := registry.Register(Definition{Name: "social", Description: "Manage consent-based social interactions.", Ephemeral: true,
			Subcommands: []SubcommandDefinition{
				{Name: "consent", Description: "Choose whether you receive social interactions.", Options: []OptionDefinition{{Name: "setting", Description: "Your participation preference.", Type: OptionString, Required: true, Choices: []OptionChoice{{Name: "Opt in", Value: "on"}, {Name: "Opt out", Value: "off"}}}}},
				{Name: "hug", Description: "Send a consent-based hug.", Options: []OptionDefinition{{Name: "user", Description: "Guild member to hug.", Type: OptionUser, Required: true}}},
				{Name: "boop", Description: "Send a consent-based boop.", Options: []OptionDefinition{{Name: "user", Description: "Guild member to boop.", Type: OptionUser, Required: true}}},
				{Name: "compliment", Description: "Share a kind compliment.", Options: []OptionDefinition{{Name: "user", Description: "Guild member to compliment.", Type: OptionUser, Required: true}}},
				{Name: "highfive", Description: "Send a consent-based high five.", Options: []OptionDefinition{{Name: "user", Description: "Guild member to high five.", Type: OptionUser, Required: true}}},
			}, Handler: func(ctx context.Context, args []string) (string, error) {
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" {
					return "Social interactions are available only inside a server.", nil
				}
				if len(args) == 2 && args[0] == "consent" && (args[1] == "on" || args[1] == "off") && invocation.RequestID != "" {
					_, err := socialDB.SetSocialConsent(ctx, invocation.GuildID, invocation.UserID, args[1] == "on", invocation.RequestID)
					if err != nil {
						return "I couldn't save your social preference right now.", nil
					}
					return "Your social preference has been saved for this server.", nil
				}
				if len(args) != 2 || invocation.RequestID == "" ||
					(args[0] != "hug" && args[0] != "boop" && args[0] != "compliment" && args[0] != "highfive") {
					return "Choose `consent on`, `consent off`, or an interaction with a server member.", nil
				}
				recipientID := normalizeUserID(args[1])
				if recipientID == "" || recipientID == invocation.UserID || invocation.GuildMemberCheck == nil {
					return "Choose another current member of this server.", nil
				}
				member, err := invocation.GuildMemberCheck.IsGuildMember(ctx, invocation.GuildID, recipientID)
				if err != nil || !member {
					return "I couldn't verify that member in this server.", nil
				}
				_, err = socialDB.ApplySocialAction(ctx, invocation.GuildID, invocation.UserID, recipientID, args[0], invocation.RequestID)
				if err != nil {
					var consent SocialConsentRequiredError
					if errors.As(err, &consent) && consent.IsSocialConsentRequired() {
						return "This interaction is available only when both members have opted in.", nil
					}
					var cooldown SocialCooldownError
					if errors.As(err, &cooldown) && cooldown.IsSocialCooldown() {
						return "Please give that interaction a little time before sending another.", nil
					}
					return "I couldn't complete that interaction right now.", nil
				}
				return map[string]string{"hug": "A hug was shared warmly.", "boop": "A gentle boop was shared.",
					"compliment": "A kind compliment was shared.", "highfive": "A high five was shared!"}[args[0]], nil
			}}); err != nil {
			return nil, err
		}
	}
	if relationshipDB, ok := database.(RelationshipDatabase); ok {
		if err := registry.Register(Definition{Name: "marry", Description: "Manage a mutually agreed relationship.", Ephemeral: true,
			Subcommands: []SubcommandDefinition{
				{Name: "propose", Description: "Send a relationship proposal to a server member.", Options: []OptionDefinition{{Name: "user", Description: "Member to receive the proposal.", Type: OptionUser, Required: true}}},
				{Name: "accept", Description: "Accept the proposal addressed to you."},
				{Name: "decline", Description: "Decline the proposal addressed to you."},
				{Name: "cancel", Description: "Withdraw a proposal you sent."},
			}, Handler: relationshipCommandHandler(relationshipDB, "marry")}); err != nil {
			return nil, err
		}
		if err := registry.Register(Definition{Name: "marriage", Description: "Privately view your current relationship status.", Ephemeral: true,
			Handler: relationshipCommandHandler(relationshipDB, "get")}); err != nil {
			return nil, err
		}
		if err := registry.Register(Definition{Name: "divorce", Description: "End your accepted relationship.", Ephemeral: true,
			Handler: relationshipCommandHandler(relationshipDB, "divorce")}); err != nil {
			return nil, err
		}
	}
	if err := registry.Register(Definition{Name: "db-health", Description: "Check whether the connected NekoDB is reachable.", Handler: func(ctx context.Context, _ []string) (string, error) {
		if database == nil {
			return "NekoDB is not configured.", nil
		}
		if readiness, ok := database.(ReadinessDatabase); ok {
			if err := readiness.Ready(ctx); err != nil {
				return "NekoDB is unavailable or not ready right now.", nil
			}
			return "NekoDB is reachable, authenticated, and ready.", nil
		}
		if err := database.Health(ctx); err != nil {
			return "NekoDB is unavailable right now.", nil
		}
		return "NekoDB is reachable and authenticated.", nil
	}}); err != nil {
		return nil, err
	}
	if statsDB, ok := database.(StorageStatsDatabase); ok {
		if err := registry.Register(Definition{Name: "db-stats", Description: "Show NekoDB storage capacity for server administrators.", Ephemeral: true, Handler: func(ctx context.Context, args []string) (string, error) {
			if len(args) != 0 {
				return "Use this command without extra arguments.", nil
			}
			invocation, valid := InvocationFromContext(ctx)
			if !valid || invocation.GuildID == "" || invocation.UserID == "" {
				return "NekoDB storage statistics are available only inside a server.", nil
			}
			if !invocation.Administrator {
				return "This diagnostic is available only to server administrators.", nil
			}
			stats, err := statsDB.Readiness(ctx)
			if err != nil || !validStorageStats(stats) {
				return "NekoDB storage statistics are unavailable right now.", nil
			}
			return fmt.Sprintf("NekoDB storage capacity\nLive keys: %d/%d (%.1f%%)\nReceipts: %d/%d (%.1f%%)\nWAL: %d/%d bytes (%.1f%%)\nStatus: ready",
				stats.LiveKeys, stats.MaxLiveKeys, capacityPercent(int64(stats.LiveKeys), int64(stats.MaxLiveKeys)),
				stats.Receipts, stats.MaxReceipts, capacityPercent(int64(stats.Receipts), int64(stats.MaxReceipts)),
				stats.WALBytes, stats.MaxWALBytes, capacityPercent(stats.WALBytes, stats.MaxWALBytes)), nil
		}}); err != nil {
			return nil, err
		}
	}
	if economy, ok := database.(EconomyDatabase); ok {
		if err := registry.Register(Definition{Name: "daily", Description: "Claim your guild's daily reward.", Handler: func(ctx context.Context, args []string) (string, error) {
			if len(args) != 0 {
				return "Use this command without extra arguments.", nil
			}
			invocation, valid := InvocationFromContext(ctx)
			if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
				return "Daily rewards are available only in a server.", nil
			}
			reward, balance, streak, duplicate, err := economy.Daily(ctx, invocation.GuildID, invocation.UserID, invocation.RequestID)
			var cooldown CooldownError
			if errors.As(err, &cooldown) && cooldown.IsCooldown() {
				return "Your daily reward is not ready yet. Please come back after the cooldown.", nil
			}
			if isTransactionConflict(err) {
				return "", &PrivateResponseError{Message: "Your daily claim couldn't be confirmed. No reward was recorded; please try again shortly."}
			}
			if err != nil {
				slog.WarnContext(ctx, "NekoDB economy operation failed", "command", "daily", "error_class", safeEconomyErrorClass(err))
				if isRemoteErrorCode(err, "COMMIT_UNKNOWN") {
					return "", &PrivateResponseError{Message: "I couldn't confirm whether your daily reward was recorded. Check your balance before trying another claim."}
				}
				if isRemoteErrorCode(err, "NOT_FOUND") || isRemoteErrorCode(err, "DISABLED") {
					return "", &PrivateResponseError{Message: "Daily rewards aren't configured or enabled for this server."}
				}
				return "", &PrivateResponseError{Message: "I couldn't complete your daily claim right now. Please try again shortly."}
			}
			if duplicate {
				currentBalance, currentStreak := balance, streak
				if profile, ok := database.(ProfileDatabase); ok {
					currentBalance, currentStreak, err = profile.Profile(ctx, invocation.GuildID, invocation.UserID)
				} else {
					currentBalance, err = economy.Balance(ctx, invocation.GuildID, invocation.UserID)
				}
				if err != nil {
					return "", &PrivateResponseError{Message: "I couldn't verify your current daily balance. Please try again shortly."}
				}
				return fmt.Sprintf("That claim is already on record: %d Neko Coins were awarded. Your current balance is %d Neko Coins, with a %d-day streak. Were you hoping I wouldn't notice? 🖤", reward, currentBalance, currentStreak), nil
			}
			if template, ok := registry.dailyRewardResponse(ctx, invocation.GuildID, invocation.UserID, invocation.RequestID, invocation.Locale); ok {
				if response, err := persona.RenderDailyRewardTemplate(template, reward, balance, streak, invocation.Locale); err == nil {
					return response, nil
				}
			}
			return persona.DailyReward(invocation.RequestID, reward, balance, streak), nil
		}}); err != nil {
			return nil, err
		}
		if err := registry.Register(Definition{Name: "balance", Description: "Show your Neko Coins balance in this server.", Ephemeral: true, Handler: func(ctx context.Context, args []string) (string, error) {
			if len(args) != 0 {
				return "Use this command without extra arguments.", nil
			}
			invocation, valid := InvocationFromContext(ctx)
			if !valid || invocation.GuildID == "" || invocation.UserID == "" {
				return "Balances are available only in a server.", nil
			}
			balance, err := economy.Balance(ctx, invocation.GuildID, invocation.UserID)
			if err != nil {
				return "I couldn't read your balance right now.", nil
			}
			return fmt.Sprintf("Your balance in this server is %d Neko Coins.", balance), nil
		}}); err != nil {
			return nil, err
		}
	}
	if history, ok := database.(EconomyHistoryDatabase); ok {
		if err := registry.Register(Definition{Name: "wallet-history", Description: "Show your recent Neko Coins transactions in this server.", Ephemeral: true,
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 0 {
					return "Use wallet-history without extra arguments.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" {
					return "Wallet history is available only in a server.", nil
				}
				if !invocation.PrivateResponse {
					return "For your privacy, please use the private /wallet-history command.", nil
				}
				page, err := history.HistoryPage(ctx, invocation.GuildID, invocation.UserID, "", 5)
				if err != nil || len(page.Entries) > 5 {
					return "I couldn't read your Neko Coins history right now.", nil
				}
				if len(page.Entries) == 0 {
					return "There are no Neko Coins transactions recorded for your wallet in this server yet.", nil
				}
				var response strings.Builder
				response.WriteString("Your recent Neko Coins activity:\n")
				for _, entry := range page.Entries {
					if entry.GuildID != invocation.GuildID || entry.UserID != invocation.UserID || entry.OccurredAt.IsZero() ||
						entry.WalletBalance < 0 || entry.BankBalance < 0 || entry.WalletDelta == 0 {
						return "Your Neko Coins history is temporarily unavailable.", nil
					}
					label := strings.ReplaceAll(entry.Kind, "-", " ")
					line := fmt.Sprintf("• %s: %+d Neko Coins · wallet %d · %s", label, entry.WalletDelta,
						entry.WalletBalance, entry.OccurredAt.UTC().Format("2006-01-02 15:04 UTC"))
					if entry.BankDelta != 0 {
						line += fmt.Sprintf(" · bank %+d", entry.BankDelta)
					}
					if entry.CounterpartyID != "" {
						line += " · member `" + entry.CounterpartyID + "`"
					}
					response.WriteString(line + "\n")
				}
				return strings.TrimSpace(response.String()), nil
			}}); err != nil {
			return nil, err
		}
	}
	if auditor, ok := database.(WalletAuditDatabase); ok {
		if err := registry.Register(Definition{Name: "wallet-audit", Description: "Verify your Neko Coins ledger in this server.", Ephemeral: true,
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 0 {
					return "Use wallet-audit without extra arguments.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" {
					return "Wallet audits are available only inside a server.", nil
				}
				if !invocation.PrivateResponse {
					return "For your privacy, please use the private /wallet-audit command.", nil
				}
				if !invocation.Administrator {
					return "Wallet audits are available only to server administrators.", nil
				}
				report, err := auditor.ReconcileWallet(ctx, invocation.GuildID, invocation.UserID)
				if report.GuildID != invocation.GuildID || report.UserID != invocation.UserID {
					return "I couldn't verify your Neko Coins ledger right now. No data was changed.", nil
				}
				if !report.Consistent {
					return "Your Neko Coins ledger could not be fully verified. No data was changed; please ask an operator to review the database.", nil
				}
				if err != nil {
					return "I couldn't verify your Neko Coins ledger right now. No data was changed.", nil
				}
				return fmt.Sprintf("Your Neko Coins ledger is consistent. Verified entries: %d. No data was changed.", report.LedgerEntries), nil
			}}); err != nil {
			return nil, err
		}
	}
	if profiles, ok := database.(ProfileDatabase); ok {
		if err := registry.Register(Definition{Name: "profile", Description: "Show your Neko Coins balance and daily streak in this server.", Ephemeral: true,
			EmbedHandler: func(ctx context.Context, args []string) (EmbedResponse, error) {
				if len(args) != 0 {
					return EmbedResponse{Title: "Neko-Tori profile", Description: "Use this command without extra arguments.", Color: 0x7B4B94}, nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" {
					return EmbedResponse{Title: "Neko-Tori profile", Description: "Profiles are available only in a server.", Color: 0x7B4B94}, nil
				}
				fields := make([]EmbedField, 0, 7)
				description := "Your profile for this server."
				if fullProfile, ok := database.(FullProfileDatabase); ok {
					profile, profileErr := fullProfile.FullProfile(ctx, invocation.GuildID, invocation.UserID)
					if profileErr != nil {
						return EmbedResponse{Title: "Neko-Tori profile", Description: "I couldn't read your profile right now.", Color: 0x7B4B94}, nil
					}
					if profile.GuildID != invocation.GuildID || profile.UserID != invocation.UserID || profile.Balance < 0 || profile.BankBalance < 0 || profile.Experience < 0 || profile.Level < 1 {
						return EmbedResponse{Title: "Neko-Tori profile", Description: "I couldn't verify your profile right now.", Color: 0x7B4B94}, nil
					}
					fields = append(fields,
						EmbedField{Name: "Neko Coins", Value: fmt.Sprintf("Wallet: %d\nGuild bank: %d", profile.Balance, profile.BankBalance)},
						EmbedField{Name: "Daily streak", Value: fmt.Sprintf("%d days", profile.DailyStreak), Inline: true},
						EmbedField{Name: "Progress", Value: fmt.Sprintf("%d XP · Level %d", profile.Experience, profile.Level), Inline: true},
						EmbedField{Name: "Prestige", Value: fmt.Sprintf("%d", profile.Prestige), Inline: true})
					description = fmt.Sprintf("Your Neko Coins profile: %d in your wallet and %d in the guild bank. Daily streak: %d. XP: %d. Level: %d. Prestige: %d.", profile.Balance, profile.BankBalance, profile.DailyStreak, profile.Experience, profile.Level, profile.Prestige)
				} else if bankProgress, ok := database.(BankProgressDatabase); ok {
					wallet, bank, streak, xp, level, progressErr := bankProgress.BankProgress(ctx, invocation.GuildID, invocation.UserID)
					if progressErr != nil {
						return EmbedResponse{Title: "Neko-Tori profile", Description: "I couldn't read your profile right now.", Color: 0x7B4B94}, nil
					}
					fields = append(fields, EmbedField{Name: "Neko Coins", Value: fmt.Sprintf("Wallet: %d\nGuild bank: %d", wallet, bank)},
						EmbedField{Name: "Daily streak", Value: fmt.Sprintf("%d days", streak), Inline: true},
						EmbedField{Name: "Progress", Value: fmt.Sprintf("%d XP · Level %d", xp, level), Inline: true})
					description = fmt.Sprintf("Your Neko Coins profile: %d in your wallet and %d in the guild bank. Daily streak: %d. XP: %d. Level: %d.", wallet, bank, streak, xp, level)
				} else if progress, ok := database.(ExperienceProfileDatabase); ok {
					balance, streak, xp, level, progressErr := progress.Progress(ctx, invocation.GuildID, invocation.UserID)
					if progressErr != nil {
						return EmbedResponse{Title: "Neko-Tori profile", Description: "I couldn't read your profile right now.", Color: 0x7B4B94}, nil
					}
					fields = append(fields, EmbedField{Name: "Neko Coins", Value: fmt.Sprintf("%d", balance), Inline: true},
						EmbedField{Name: "Daily streak", Value: fmt.Sprintf("%d days", streak), Inline: true},
						EmbedField{Name: "Progress", Value: fmt.Sprintf("%d XP · Level %d", xp, level), Inline: true})
					description = fmt.Sprintf("Your Neko Coins profile: %d Neko Coins. Daily streak: %d. XP: %d. Level: %d.", balance, streak, xp, level)
				} else {
					balance, streak, profileErr := profiles.Profile(ctx, invocation.GuildID, invocation.UserID)
					if profileErr != nil {
						return EmbedResponse{Title: "Neko-Tori profile", Description: "I couldn't read your profile right now.", Color: 0x7B4B94}, nil
					}
					fields = append(fields, EmbedField{Name: "Neko Coins", Value: fmt.Sprintf("%d", balance), Inline: true},
						EmbedField{Name: "Daily streak", Value: fmt.Sprintf("%d days", streak), Inline: true})
					description = fmt.Sprintf("Your Neko Coins profile: %d Neko Coins. Daily streak: %d.", balance, streak)
				}
				timezone := "Not configured"
				if preferences, ok := database.(ProfileTimezoneDatabase); ok {
					stored, found, preferenceErr := preferences.ProfileTimezone(ctx, invocation.GuildID, invocation.UserID)
					if preferenceErr != nil {
						return EmbedResponse{Title: "Neko-Tori profile", Description: "I couldn't read your profile right now.", Color: 0x7B4B94}, nil
					}
					if found {
						timezone = stored
					}
				}
				fields = append(fields, EmbedField{Name: "Timezone", Value: timezone, Inline: true})
				return EmbedResponse{Title: "Neko-Tori profile", Description: description, Color: 0x7B4B94, Fields: fields}, nil
			}}); err != nil {
			return nil, err
		}
	}
	if _, hasBankProgress := database.(BankProgressDatabase); hasBankProgress || supportsExperienceProfile(database) || supportsAchievements(database) {
		if err := registry.Register(Definition{Name: "achievements", Description: "View achievements or claim an unlocked Neko Coins reward.", Ephemeral: true,
			Options: []OptionDefinition{{Name: "claim", Description: "Achievement ID to claim, if unlocked.", Type: OptionString}},
			EmbedHandler: func(ctx context.Context, args []string) (EmbedResponse, error) {
				if len(args) == 1 && strings.TrimSpace(args[0]) == "" {
					args = nil
				}
				if len(args) > 1 {
					return EmbedResponse{Title: "Neko-Tori achievements", Description: "View your achievements, or provide one achievement ID to claim its reward.", Color: 0x7B4B94}, nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" {
					return EmbedResponse{Title: "Neko-Tori achievements", Description: "Achievements are available only inside a server.", Color: 0x7B4B94}, nil
				}
				if achievementDB, ok := database.(AchievementDatabase); ok {
					action, achievementID := "list", ""
					if len(args) == 1 {
						action, achievementID = "claim", strings.ToLower(strings.TrimSpace(args[0]))
						if !catalogIDPattern.MatchString(achievementID) || invocation.RequestID == "" {
							return EmbedResponse{Title: "Neko-Tori achievements", Description: "Use a valid achievement ID from your list to claim its reward.", Color: 0x7B4B94}, nil
						}
					}
					result, duplicate, err := achievementDB.Achievement(ctx, invocation.GuildID, invocation.UserID,
						action, achievementID, invocation.RequestID, func() string {
							if action == "claim" {
								return invocation.RequestID
							}
							return ""
						}())
					if err != nil {
						var locked interface{ IsAchievementLocked() bool }
						if errors.As(err, &locked) && locked.IsAchievementLocked() {
							return EmbedResponse{Title: "Achievement locked", Description: "That milestone isn't unlocked yet. Keep playing; your progress stays in this server.", Color: 0x7B4B94}, nil
						}
						var claimed interface{ IsAchievementClaimed() bool }
						if errors.As(err, &claimed) && claimed.IsAchievementClaimed() {
							return EmbedResponse{Title: "Already claimed", Description: "That achievement reward has already been claimed in this server.", Color: 0x7B4B94}, nil
						}
						return EmbedResponse{Title: "Neko-Tori achievements", Description: "I couldn't confirm that achievement with NekoDB. Please retry the same interaction.", Color: 0x7B4B94}, nil
					}
					if action == "claim" {
						message := fmt.Sprintf("You claimed **%d Neko Coins** for **%s**. Your wallet now holds **%d Neko Coins**.",
							result.RewardNekoCoins, achievementID, result.Balance)
						if duplicate {
							message = fmt.Sprintf("That reward was already recorded: **%d Neko Coins** for **%s**. Your wallet holds **%d Neko Coins**.",
								result.RewardNekoCoins, achievementID, result.Balance)
						}
						return EmbedResponse{Title: "Achievement reward", Description: message, Color: 0x7B4B94}, nil
					}
					fields := make([]EmbedField, 0, len(result.Items))
					for _, item := range result.Items {
						state := "Locked"
						if item.Claimed {
							state = "Claimed"
						} else if item.Unlocked {
							state = "Unlocked — use `/achievements claim:" + item.ID + "` or `nya!achievements " + item.ID + "`"
						}
						fields = append(fields, EmbedField{Name: item.Name, Value: fmt.Sprintf("%s · Reward: %d Neko Coins", state, item.RewardNekoCoins), Inline: false})
					}
					return EmbedResponse{Title: "Neko-Tori achievements", Description: "Milestones and one-time rewards are stored by NekoDB for this server.",
						Color: 0x7B4B94, Fields: fields}, nil
				}
				if len(args) != 0 {
					return EmbedResponse{Title: "Neko-Tori achievements", Description: "This database does not support durable achievement claims yet.", Color: 0x7B4B94}, nil
				}
				wallet, streak, xp, level, err := readMilestoneProfile(ctx, database, invocation.GuildID, invocation.UserID)
				if err != nil {
					return EmbedResponse{Title: "Neko-Tori achievements", Description: "I couldn't read your guild profile right now.", Color: 0x7B4B94}, nil
				}
				milestones := []struct {
					name, criterion string
					unlocked        bool
				}{
					{name: "First Steps", criterion: "earn 1 XP", unlocked: xp >= 1},
					{name: "Steady Paws", criterion: "reach a 7-day daily streak", unlocked: streak >= 7},
					{name: "Coin Keeper", criterion: "hold 1,000 Neko Coins in your wallet", unlocked: wallet >= 1000},
					{name: "Level Five", criterion: "reach level 5", unlocked: level >= 5},
				}
				fields := make([]EmbedField, 0, len(milestones))
				for _, milestone := range milestones {
					state := "Locked — " + milestone.criterion
					if milestone.unlocked {
						state = "Unlocked"
					}
					fields = append(fields, EmbedField{Name: milestone.name, Value: state, Inline: true})
				}
				return EmbedResponse{Title: "Neko-Tori achievements", Description: "Live milestones derived from your current profile in this server; these are not permanent historical unlocks.", Color: 0x7B4B94, Fields: fields}, nil
			}}); err != nil {
			return nil, err
		}
	}
	if preferences, ok := database.(ProfileTimezoneDatabase); ok {
		if err := registry.Register(Definition{Name: "timezone", Description: "Set the timezone shown on your Neko-Tori profile.", Ephemeral: true,
			Options: []OptionDefinition{{Name: "zone", Description: "IANA timezone, such as Europe/Berlin or UTC.", Type: OptionString, Required: true}},
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 1 || len(args[0]) > 128 || strings.TrimSpace(args[0]) != args[0] || args[0] == "Local" {
					return "Provide a valid IANA timezone such as Europe/Berlin or UTC.", nil
				}
				if _, err := time.LoadLocation(args[0]); err != nil {
					return "I don't recognize that IANA timezone. Try a name such as Europe/Berlin or UTC.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Timezone preferences can only be saved from a server interaction.", nil
				}
				if err := preferences.SetProfileTimezone(ctx, invocation.GuildID, invocation.UserID, args[0], invocation.RequestID); err != nil {
					return "I couldn't confirm that timezone update. Please retry the same request.", nil
				}
				return fmt.Sprintf("Your profile timezone for this server is now %s.", args[0]), nil
			}}); err != nil {
			return nil, err
		}
	}
	if birthdays, ok := database.(ProfileBirthdayDatabase); ok {
		if err := registry.Register(Definition{Name: "birthday", Description: "Privately manage your birthday month and day.", Ephemeral: true,
			Subcommands: []SubcommandDefinition{
				{Name: "set", Description: "Save your birthday month and day for this server.", Options: []OptionDefinition{{Name: "date", Description: "Month and day in MM-DD format; no year is stored.", Type: OptionString, Required: true}}},
				{Name: "view", Description: "Privately view your saved birthday date."},
				{Name: "clear", Description: "Remove your saved birthday date."},
			}, Handler: func(ctx context.Context, args []string) (string, error) {
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" {
					return "Birthday preferences are available only in a server.", nil
				}
				if !invocation.PrivateResponse {
					return "Birthday preferences contain personal information. Please use the private /birthday command.", nil
				}
				if len(args) == 2 && args[0] == "set" {
					if !validMonthDay(args[1]) || invocation.RequestID == "" {
						return "Use a valid calendar date in MM-DD format, such as 04-23. No year is collected.", nil
					}
					if err := birthdays.SetProfileBirthday(ctx, invocation.GuildID, invocation.UserID, args[1], invocation.RequestID); err != nil {
						return "I couldn't confirm that birthday preference. Please retry the same request.", nil
					}
					return "Your birthday month and day are saved privately for this server. I don't store a birth year or send automatic announcements.", nil
				}
				if len(args) == 1 && args[0] == "view" {
					date, found, err := birthdays.ProfileBirthday(ctx, invocation.GuildID, invocation.UserID)
					if err != nil {
						return "I couldn't read your birthday preference right now.", nil
					}
					if !found {
						return "You haven't saved a birthday date for this server.", nil
					}
					return "Your saved birthday month and day are " + date + ". This private preference doesn't include a year.", nil
				}
				if len(args) == 1 && args[0] == "clear" {
					if invocation.RequestID == "" || birthdays.ClearProfileBirthday(ctx, invocation.GuildID, invocation.UserID, invocation.RequestID) != nil {
						return "I couldn't confirm removal of that birthday preference. Please retry the same request.", nil
					}
					return "Your saved birthday date has been removed from this server profile.", nil
				}
				return "Choose birthday set <MM-DD>, view, or clear.", nil
			}}); err != nil {
			return nil, err
		}
	}
	if bank, ok := database.(BankDatabase); ok {
		for _, action := range []string{"deposit", "withdraw"} {
			bankAction := action
			if err := registry.Register(Definition{Name: bankAction, Description: "Move Neko Coins between your wallet and guild bank.", Ephemeral: true,
				Options: []OptionDefinition{{Name: "amount", Description: "Positive whole number of Neko Coins.", Type: OptionString, Required: true}},
				Handler: func(ctx context.Context, args []string) (string, error) {
					return bankActionResponse(ctx, args, bankAction, bank)
				}}); err != nil {
				return nil, err
			}
		}
		if progress, ok := database.(BankProgressDatabase); ok {
			if err := registry.Register(Definition{Name: "bank", Description: "Check or move Neko Coins in your guild bank.", Ephemeral: true,
				Subcommands: []SubcommandDefinition{
					{Name: "balance", Description: "Check your wallet and guild bank balances."},
					{Name: "deposit", Description: "Move Neko Coins from your wallet to the guild bank.", Options: []OptionDefinition{{Name: "amount", Description: "Positive whole number of Neko Coins.", Type: OptionString, Required: true}}},
					{Name: "withdraw", Description: "Move Neko Coins from the guild bank to your wallet.", Options: []OptionDefinition{{Name: "amount", Description: "Positive whole number of Neko Coins.", Type: OptionString, Required: true}}},
				}, Handler: func(ctx context.Context, args []string) (string, error) {
					if len(args) == 1 && args[0] == "balance" {
						invocation, valid := InvocationFromContext(ctx)
						if !valid || invocation.GuildID == "" || invocation.UserID == "" {
							return "The guild bank is available only in a server.", nil
						}
						wallet, balance, _, _, _, err := progress.BankProgress(ctx, invocation.GuildID, invocation.UserID)
						if err != nil {
							return "I couldn't read your bank balances right now.", nil
						}
						return fmt.Sprintf("Your Neko Coins: %d in your wallet and %d in this server's bank.", wallet, balance), nil
					}
					if len(args) == 2 && (args[0] == "deposit" || args[0] == "withdraw") {
						return bankActionResponse(ctx, args[1:], args[0], bank)
					}
					return "Choose balance, deposit, or withdraw and provide a valid amount where required.", nil
				}}); err != nil {
				return nil, err
			}
		}
	}
	if loans, ok := database.(LoanDatabase); ok {
		if err := registry.Register(Definition{Name: "kredit", Description: "Check and manage your virtual loan in Neko Coins.", Ephemeral: true,
			Subcommands: []SubcommandDefinition{
				{Name: "status", Description: "Check your current debt and wallet."},
				{Name: "borrow", Description: "Borrow Neko Coins under this server's configured terms.", Options: []OptionDefinition{{Name: "amount", Description: "Positive whole-number principal.", Type: OptionString, Required: true}}},
				{Name: "repay", Description: "Repay part or all of your outstanding debt.", Options: []OptionDefinition{{Name: "amount", Description: "Positive whole-number repayment.", Type: OptionString, Required: true}}},
			}, Handler: func(ctx context.Context, args []string) (string, error) {
				return loanResponse(ctx, args, loans)
			}}); err != nil {
			return nil, err
		}
	}
	if bounties, ok := database.(BountyDatabase); ok {
		if err := registry.Register(Definition{Name: "bounty", Description: "Post or complete a task with a Neko Coins reward held in escrow.", Ephemeral: true,
			Subcommands: []SubcommandDefinition{
				{Name: "create", Description: "Post a task and escrow its reward.", Options: []OptionDefinition{
					{Name: "amount", Description: "Positive whole-number reward in Neko Coins.", Type: OptionString, Required: true},
					{Name: "task", Description: "What needs to be done?", Type: OptionString, Required: true},
				}},
				{Name: "list", Description: "List this server's open bounties."},
				{Name: "status", Description: "Check a bounty's current state.", Options: []OptionDefinition{{Name: "id", Description: "The 16-character bounty ID.", Type: OptionString, Required: true}}},
				{Name: "claim", Description: "Claim an open task.", Options: []OptionDefinition{{Name: "id", Description: "The 16-character bounty ID.", Type: OptionString, Required: true}}},
				{Name: "approve", Description: "Approve the claimant's completed task.", Options: []OptionDefinition{{Name: "id", Description: "The 16-character bounty ID.", Type: OptionString, Required: true}}},
				{Name: "decline", Description: "Reopen a claimed task.", Options: []OptionDefinition{{Name: "id", Description: "The 16-character bounty ID.", Type: OptionString, Required: true}}},
				{Name: "cancel", Description: "Cancel an open or claimed task and refund its escrow.", Options: []OptionDefinition{{Name: "id", Description: "The 16-character bounty ID.", Type: OptionString, Required: true}}},
			}, Handler: func(ctx context.Context, args []string) (string, error) {
				return bountyResponse(ctx, args, bounties)
			}}); err != nil {
			return nil, err
		}
	}
	if giveaways, ok := database.(GiveawayDatabase); ok {
		if err := registry.Register(Definition{Name: "giveaway", Description: "Create or enter an escrow-backed Neko Coins drawing.", Ephemeral: true,
			Subcommands: []SubcommandDefinition{
				{Name: "create", Description: "Open a drawing and escrow its Neko Coins prize.", Options: []OptionDefinition{
					{Name: "amount", Description: "Positive whole-number Neko Coins prize.", Type: OptionString, Required: true},
					{Name: "title", Description: "A short giveaway title.", Type: OptionString, Required: true},
				}},
				{Name: "list", Description: "List this server's open giveaways."},
				{Name: "status", Description: "Check a giveaway's state and winner.", Options: []OptionDefinition{{Name: "id", Description: "The 16-character giveaway ID.", Type: OptionString, Required: true}}},
				{Name: "enter", Description: "Enter an open giveaway once.", Options: []OptionDefinition{{Name: "id", Description: "The 16-character giveaway ID.", Type: OptionString, Required: true}}},
				{Name: "end", Description: "Draw one winner and release the escrowed prize.", Options: []OptionDefinition{{Name: "id", Description: "The 16-character giveaway ID.", Type: OptionString, Required: true}}},
				{Name: "cancel", Description: "Cancel an open drawing and refund its prize.", Options: []OptionDefinition{{Name: "id", Description: "The 16-character giveaway ID.", Type: OptionString, Required: true}}},
			}, Handler: func(ctx context.Context, args []string) (string, error) {
				return giveawayResponse(ctx, args, giveaways)
			}}); err != nil {
			return nil, err
		}
	}
	if upgrades, ok := database.(UpgradeDatabase); ok {
		if err := registry.Register(Definition{Name: "upgrade", Description: "Check or buy your server's work-reward upgrade.", Ephemeral: true,
			Subcommands: []SubcommandDefinition{
				{Name: "status", Description: "Check your work-upgrade level and next cost."},
				{Name: "buy", Description: "Buy the next level of your work-reward upgrade."},
			}, Handler: func(ctx context.Context, args []string) (string, error) {
				return upgradeResponse(ctx, args, upgrades)
			}}); err != nil {
			return nil, err
		}
	}
	if companies, ok := database.(CompanyDatabase); ok {
		if err := registry.Register(Definition{Name: "firma", Description: "Found and manage your virtual guild company.", Ephemeral: true,
			Subcommands: []SubcommandDefinition{
				{Name: "status", Description: "Check your company and next revenue collection."},
				{Name: "gruenden", Description: "Found your one virtual company in this server.", Options: []OptionDefinition{{Name: "name", Description: "A one-line company name, up to 48 characters.", Type: OptionString, Required: true}}},
				{Name: "rename", Description: "Rename your virtual company.", Options: []OptionDefinition{{Name: "name", Description: "A new one-line company name, up to 48 characters.", Type: OptionString, Required: true}}},
				{Name: "collect", Description: "Collect the fixed daily virtual company revenue."},
				{Name: "upgrade", Description: "Upgrade your company's fixed daily revenue."},
			}, Handler: func(ctx context.Context, args []string) (string, error) {
				return companyResponse(ctx, args, companies)
			}}); err != nil {
			return nil, err
		}
	}
	if companies, ok := database.(CompanyPortfolioDatabase); ok {
		if err := registry.Register(Definition{Name: "firmen", Description: "Browse and manage your guild-scoped virtual company portfolio.", Ephemeral: true,
			Subcommands: []SubcommandDefinition{
				{Name: "katalog", Description: "List configured virtual company types and your holdings."},
				{Name: "status", Description: "Check the portfolio or one company type.", Options: []OptionDefinition{{Name: "company_id", Description: "Optional ID from the company catalog.", Type: OptionString}}},
				{Name: "gruenden", Description: "Found one configured company type.", Options: []OptionDefinition{
					{Name: "company_id", Description: "Configured company ID from the catalog.", Type: OptionString, Required: true},
					{Name: "name", Description: "Your company name, up to 48 characters.", Type: OptionString, Required: true}}},
				{Name: "rename", Description: "Rename one of your companies.", Options: []OptionDefinition{
					{Name: "company_id", Description: "Owned company ID from the catalog.", Type: OptionString, Required: true},
					{Name: "name", Description: "A new company name, up to 48 characters.", Type: OptionString, Required: true}}},
				{Name: "collect", Description: "Collect one company's available revenue.", Options: []OptionDefinition{{Name: "company_id", Description: "Owned company ID from the catalog.", Type: OptionString, Required: true}}},
				{Name: "upgrade", Description: "Upgrade one owned company.", Options: []OptionDefinition{{Name: "company_id", Description: "Owned company ID from the catalog.", Type: OptionString, Required: true}}},
			}, Handler: func(ctx context.Context, args []string) (string, error) {
				return companyPortfolioResponse(ctx, args, companies)
			}}); err != nil {
			return nil, err
		}
	}
	if properties, ok := database.(PropertyDatabase); ok {
		if err := registry.Register(Definition{Name: "immobilie", Description: "Buy and manage your virtual server property.", Ephemeral: true,
			Subcommands: []SubcommandDefinition{
				{Name: "status", Description: "Check your property catalog and next collection.", Options: []OptionDefinition{{Name: "property_id", Description: "Optional configured property ID to inspect.", Type: OptionString}}},
				{Name: "katalog", Description: "List configured virtual properties and your holdings."},
				{Name: "kaufen", Description: "Buy one configured virtual property in this server.", Options: []OptionDefinition{{Name: "property_id", Description: "Property ID shown by status.", Type: OptionString}}},
				{Name: "collect", Description: "Collect configured property income.", Options: []OptionDefinition{{Name: "property_id", Description: "Owned property ID shown by status.", Type: OptionString}}},
			}, Handler: func(ctx context.Context, args []string) (string, error) {
				return propertyResponse(ctx, args, properties)
			}}); err != nil {
			return nil, err
		}
	}
	if rigs, ok := database.(MiningRigDatabase); ok {
		if err := registry.Register(Definition{Name: "rig", Description: "Build and manage your virtual mining rig.", Ephemeral: true,
			Subcommands: []SubcommandDefinition{
				{Name: "status", Description: "Check your rig, virtual asset balance and wallet."},
				{Name: "build", Description: "Build your server-scoped virtual rig."},
				{Name: "power", Description: "Pay Neko Coins for one 24-hour rig cycle."},
				{Name: "collect", Description: "Collect completed virtual production."},
			}, Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 1 || (args[0] != "status" && args[0] != "build" && args[0] != "power" && args[0] != "collect") {
					return "Choose `rig status`, `rig build`, `rig power`, or `rig collect`.", nil
				}
				return miningRigResponse(ctx, args[0], rigs)
			}}); err != nil {
			return nil, err
		}
		if err := registry.Register(Definition{Name: "strom", Description: "Pay your virtual rig's Neko Coins electricity bill.", Ephemeral: true,
			Subcommands: []SubcommandDefinition{{Name: "zahlen", Description: "Pay for one 24-hour production cycle."}},
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 1 || args[0] != "zahlen" {
					return "Choose `strom zahlen`.", nil
				}
				return miningRigResponse(ctx, "power", rigs)
			}}); err != nil {
			return nil, err
		}
	}
	if prestige, ok := database.(PrestigeDatabase); ok {
		if err := registry.Register(Definition{Name: "prestige", Description: "Reset guild XP after reaching the configured prestige level.", Ephemeral: true,
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 0 {
					return "Use `prestige` to claim once you have reached this server's configured level.", nil
				}
				return prestigeResponse(ctx, prestige)
			}}); err != nil {
			return nil, err
		}
	}
	if transfer, ok := database.(TransferDatabase); ok {
		if err := registry.Register(Definition{Name: "pay", Description: "Send Neko Coins to another member of this server.", Ephemeral: true,
			Options: []OptionDefinition{
				{Name: "recipient", Description: "Member who will receive the Neko Coins.", Type: OptionUser, Required: true},
				{Name: "amount", Description: "Positive whole number of Neko Coins.", Type: OptionString, Required: true},
			}, Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 2 {
					return "Use pay with a member and a positive whole-number amount.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Wallet transfers are available only in a server.", nil
				}
				recipient := normalizeUserID(args[0])
				amount, parseErr := strconv.ParseInt(args[1], 10, 64)
				if recipient == "" || recipient == invocation.UserID || parseErr != nil || amount <= 0 {
					return "Choose another server member and a positive whole-number amount.", nil
				}
				senderBalance, _, duplicate, err := transfer.Transfer(ctx, invocation.GuildID, invocation.UserID, recipient, amount, invocation.RequestID)
				var insufficient InsufficientFundsError
				if errors.As(err, &insufficient) && insufficient.IsInsufficientFunds() {
					return "Your wallet does not have enough Neko Coins for that transfer.", nil
				}
				if isTransactionConflict(err) {
					return "A wallet update happened at the same time. Please retry; this transfer was not recorded.", nil
				}
				if err != nil {
					slog.WarnContext(ctx, "NekoDB economy operation failed", "command", "pay", "error_class", safeEconomyErrorClass(err))
					if isRemoteErrorCode(err, "COMMIT_UNKNOWN") {
						return "I couldn't confirm whether that transfer was recorded. Check both wallets before making another transfer.", nil
					}
					if isIdempotencyConflict(err) {
						return "That transfer request ID conflicts with an earlier request. Check both wallets before trying again.", nil
					}
					return "I couldn't complete that transfer right now.", nil
				}
				if duplicate {
					return fmt.Sprintf("That transfer was already recorded. Your balance is %d Neko Coins.", senderBalance), nil
				}
				return fmt.Sprintf("Sent %d Neko Coins to member `%s`. Your balance is %d.", amount, recipient, senderBalance), nil
			}}); err != nil {
			return nil, err
		}
	}
	if rob, ok := database.(RobDatabase); ok {
		if err := registry.Register(Definition{Name: "rob", Description: "Attempt a fictional Neko Coins robbery against a server member.", Ephemeral: true,
			Options: []OptionDefinition{{Name: "user", Description: "Member whose wallet you will attempt to rob.", Type: OptionUser, Required: true}},
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 1 {
					return "Choose one other member of this server for your robbery attempt.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Robbery attempts are available only inside a server.", nil
				}
				target := normalizeUserID(args[0])
				if target == "" || target == invocation.UserID {
					return "Choose another member of this server.", nil
				}
				if invocation.GuildMemberCheck == nil {
					return "I can't verify that member in this server right now.", nil
				}
				isMember, err := invocation.GuildMemberCheck.IsGuildMember(ctx, invocation.GuildID, target)
				if err != nil || !isMember {
					return "Choose a member of this server that I can verify.", nil
				}
				result, duplicate, err := rob.Rob(ctx, invocation.GuildID, invocation.UserID, target, invocation.RequestID)
				var cooldown CooldownError
				if errors.As(err, &cooldown) && cooldown.IsCooldown() {
					return "That was quite enough mischief for now. Your next attempt is still cooling down.", nil
				}
				if isTransactionConflict(err) {
					return "A wallet update happened at the same time. Please try again later.", nil
				}
				if err != nil {
					slog.WarnContext(ctx, "NekoDB economy operation failed", "command", "rob", "error_class", safeEconomyErrorClass(err))
					if isRemoteErrorCode(err, "COMMIT_UNKNOWN") || isIdempotencyConflict(err) {
						return "I couldn't confirm that robbery attempt. Check your wallet before making another attempt.", nil
					}
					return "I couldn't complete that robbery attempt right now.", nil
				}
				if duplicate {
					if result.Succeeded {
						return fmt.Sprintf("That attempt was already recorded: you took %d Neko Coins. Your balance is %d.", result.Amount, result.ActorBalance), nil
					}
					return "That attempt was already recorded, and the target got away.", nil
				}
				if !result.Succeeded {
					return "The attempt failed; no Neko Coins changed hands. Try again after the cooldown.", nil
				}
				return fmt.Sprintf("You got away with %d Neko Coins. Your balance is %d. This is only a virtual Neko-Tori game.", result.Amount, result.ActorBalance), nil
			}}); err != nil {
			return nil, err
		}
	}
	if refunds, ok := database.(RefundDatabase); ok {
		if err := registry.Register(Definition{Name: "refund", Description: "Refund one of your own Neko Coins purchases.", Ephemeral: true,
			Options: []OptionDefinition{{Name: "reference", Description: "Purchase reference shown when you bought the item.", Type: OptionString, Required: true}},
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 1 || !discordUserIDPattern.MatchString(args[0]) {
					return "Provide the numeric purchase reference from your purchase confirmation.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Purchase refunds are available only in the server where you bought the item.", nil
				}
				name, amount, balance, duplicate, err := refunds.Refund(ctx, invocation.GuildID, invocation.UserID,
					args[0], invocation.RequestID)
				var missing purchaseNotFound
				if errors.As(err, &missing) && missing.IsPurchaseNotFound() {
					return "I couldn't find that purchase for your account in this server.", nil
				}
				var refunded alreadyRefunded
				if errors.As(err, &refunded) && refunded.IsAlreadyRefunded() {
					return "That purchase has already been refunded.", nil
				}
				var equipped itemEquipped
				if errors.As(err, &equipped) && equipped.IsItemEquipped() {
					return "Unequip your last copy of that item before requesting a refund.", nil
				}
				if err != nil {
					return "I couldn't confirm the refund. Please retry the same request or contact the server team.", nil
				}
				if duplicate {
					return fmt.Sprintf("That refund is already recorded for %s. Your balance is %d Neko Coins.", name, balance), nil
				}
				return fmt.Sprintf("Refunded %s for %d Neko Coins. Your balance is now %d.", name, amount, balance), nil
			}}); err != nil {
			return nil, err
		}
	}
	if rewards, ok := database.(CooldownRewardDatabase); ok {
		for _, name := range []string{"weekly", "work"} {
			rewardName := name
			if err := registry.Register(Definition{Name: rewardName, Description: "Claim your guild's " + rewardName + " Neko Coins reward.", Ephemeral: true,
				Handler: func(ctx context.Context, args []string) (string, error) {
					if len(args) != 0 {
						return "Use this command without extra arguments.", nil
					}
					invocation, valid := InvocationFromContext(ctx)
					if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
						return "This reward is available only in a server.", nil
					}
					amount, balance, duplicate, err := rewards.Reward(ctx, rewardName, invocation.GuildID, invocation.UserID, invocation.RequestID)
					var cooldown CooldownError
					if errors.As(err, &cooldown) && cooldown.IsCooldown() {
						return fmt.Sprintf("Your %s reward is not ready yet. Please come back after its cooldown.", rewardName), nil
					}
					if isTransactionConflict(err) {
						return fmt.Sprintf("Your %s reward met a brief update conflict. Please try again; no reward was recorded.", rewardName), nil
					}
					if err != nil {
						slog.WarnContext(ctx, "NekoDB economy operation failed", "command", rewardName, "error_class", safeEconomyErrorClass(err))
						if isRemoteErrorCode(err, "COMMIT_UNKNOWN") {
							return fmt.Sprintf("I couldn't confirm whether your %s reward was recorded. Check your Neko Coins balance before claiming again.", rewardName), nil
						}
						if isRemoteErrorCode(err, "NOT_FOUND") || isRemoteErrorCode(err, "DISABLED") {
							return fmt.Sprintf("The %s reward isn't configured or enabled for this server.", rewardName), nil
						}
						return fmt.Sprintf("I couldn't process your %s reward right now.", rewardName), nil
					}
					if duplicate {
						return fmt.Sprintf("That %s reward was already recorded. Your balance is %d Neko Coins.", rewardName, balance), nil
					}
					return fmt.Sprintf("You received %d Neko Coins from your %s reward! Your balance is %d.", amount, rewardName, balance), nil
				}}); err != nil {
				return nil, err
			}
		}
	}
	if rewards, ok := database.(GatheringRewardDatabase); ok {
		for _, name := range []string{"fishing", "mining", "crime"} {
			rewardName := name
			if err := registry.Register(Definition{Name: rewardName, Description: "Try your luck at " + rewardName + " for Neko Coins.", Ephemeral: true,
				Handler: func(ctx context.Context, args []string) (string, error) {
					if len(args) != 0 {
						return "Use this command without extra arguments.", nil
					}
					invocation, valid := InvocationFromContext(ctx)
					if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
						return "This activity is available only in a server.", nil
					}
					outcome, amount, balance, duplicate, err := rewards.GatheringReward(ctx, rewardName, invocation.GuildID, invocation.UserID, invocation.RequestID)
					var cooldown CooldownError
					if errors.As(err, &cooldown) && cooldown.IsCooldown() {
						return fmt.Sprintf("Your %s cooldown is still active. Please try again later.", rewardName), nil
					}
					if isTransactionConflict(err) {
						return fmt.Sprintf("Your %s activity met a brief update conflict. Please try again; no reward was recorded.", rewardName), nil
					}
					if err != nil {
						slog.WarnContext(ctx, "NekoDB economy operation failed", "command", rewardName, "error_class", safeEconomyErrorClass(err))
						var remote interface{ ErrorCode() string }
						if errors.As(err, &remote) {
							label := strings.ToUpper(rewardName[:1]) + rewardName[1:]
							switch remote.ErrorCode() {
							case "NOT_FOUND", "DISABLED":
								return fmt.Sprintf("%s rewards are not configured or enabled for this server. Ask a server administrator to check the NekoDB command configuration.", label), nil
							case "COMMIT_UNKNOWN":
								return fmt.Sprintf("I couldn't confirm whether your %s reward was saved. Check your Neko Coin balance before trying again.", rewardName), nil
							}
						}
						return fmt.Sprintf("I couldn't complete your %s activity right now.", rewardName), nil
					}
					if duplicate {
						return fmt.Sprintf("That %s result was already recorded: %s, %d Neko Coins. Your balance is %d.", rewardName, outcome, amount, balance), nil
					}
					if rewardName == "crime" {
						return fmt.Sprintf("You pulled off **%s** and pocketed %d Neko Coins. Your balance is %d. This is only a virtual Neko-Tori reward.", outcome, amount, balance), nil
					}
					return fmt.Sprintf("Your %s trip found %s! You earned %d Neko Coins; your balance is %d.", rewardName, outcome, amount, balance), nil
				}}); err != nil {
				return nil, err
			}
		}
	}
	if slots, ok := database.(SlotsDatabase); ok {
		if err := registry.Register(Definition{Name: "slots", Description: "Wager Neko Coins on a three-reel spin.", Ephemeral: true,
			Options: []OptionDefinition{{Name: "bet", Description: "Positive whole-number Neko Coins wager.", Type: OptionString, Required: true}},
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 1 {
					return "Use slots with one positive whole-number wager, such as `nya!slots 25`.", nil
				}
				bet, err := strconv.ParseInt(args[0], 10, 64)
				if err != nil || bet < 1 || bet > 1_000_000_000 {
					return "Choose a wager from 1 to 1,000,000,000 Neko Coins.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Slots are available only in a server interaction with a valid request ID.", nil
				}
				spin, duplicate, err := slots.Slots(ctx, invocation.GuildID, invocation.UserID, bet, invocation.RequestID)
				var cooldown CooldownError
				switch {
				case errors.As(err, &cooldown) && cooldown.IsCooldown():
					return "The reels need a little rest. Your slots cooldown is still active.", nil
				case isInsufficientFunds(err) || isRemoteErrorCode(err, "INSUFFICIENT_FUNDS"):
					return "Your Neko Coins wallet does not cover that wager. No coins were changed.", nil
				case isRemoteErrorCode(err, "LIMIT_EXCEEDED") || isRemoteErrorCode(err, "LIMIT_REACHED") || isRemoteErrorCode(err, "INVALID_REQUEST"):
					return "That wager exceeds this server's configured slots limit. No coins were changed.", nil
				case isIdempotencyConflict(err):
					return "That interaction ID was already used for a different wager. No new spin was made.", nil
				case isTransactionConflict(err):
					return "Your spin met a brief database update conflict. Please retry the same interaction; no new wager was recorded.", nil
				case isRemoteErrorCode(err, "COMMIT_UNKNOWN"):
					return "NekoDB could not confirm whether that spin committed. Please do not place another wager until this interaction is reconciled.", nil
				case err != nil:
					return "I couldn't complete that spin right now. Your wallet was not changed unless NekoDB confirms the recorded result.", nil
				}
				joined := strings.Join(spin.Symbols[:], " · ")
				if duplicate {
					return fmt.Sprintf("That spin is already on record: **%s**. Wager: %d Neko Coins; payout: %d; net: %+d; wallet: %d.",
						joined, spin.Bet, spin.Payout, spin.Net, spin.Balance), nil
				}
				if spin.Net >= 0 {
					return fmt.Sprintf("The reels stop on **%s**! Your %d Neko Coins wager paid %d Neko Coins (%+d net). Wallet: %d.",
						joined, spin.Bet, spin.Payout, spin.Net, spin.Balance), nil
				}
				return fmt.Sprintf("No match this time: **%s**. The %d Neko Coins wager paid %d back (%d net). Wallet: %d.",
					joined, spin.Bet, spin.Payout, spin.Net, spin.Balance), nil
			}}); err != nil {
			return nil, err
		}
	}
	if crates, ok := database.(CrateOpeningDatabase); ok {
		if err := registry.Register(Definition{Name: "opencrates", Description: "Open mystery crates from your inventory.", Ephemeral: true,
			Options: []OptionDefinition{{Name: "amount", Description: "Number of crates to open (1–10).", Type: OptionString, Required: false}},
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) == 1 && strings.TrimSpace(args[0]) == "" {
					args = nil
				}
				if len(args) > 1 {
					return "Use `nya!opencrates` with an optional amount from 1 to 10.", nil
				}
				amount := int64(1)
				if len(args) == 1 {
					parsed, err := strconv.ParseInt(args[0], 10, 64)
					if err != nil || parsed < 1 || parsed > 10 {
						return "Choose between 1 and 10 crates to open.", nil
					}
					amount = parsed
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Crates can only be opened in a server interaction with a valid request ID.", nil
				}
				opened, duplicate, err := crates.OpenCrates(ctx, invocation.GuildID, invocation.UserID, amount, invocation.RequestID)
				var cooldown CooldownError
				switch {
				case errors.As(err, &cooldown) && cooldown.IsCooldown():
					return "Your crates need a moment before the next opening. No items were changed.", nil
				case isRemoteErrorCode(err, "ITEM_NOT_OWNED"):
					return "You don't have enough of that crate in this server's inventory.", nil
				case isRemoteErrorCode(err, "LIMIT_EXCEEDED") || isRemoteErrorCode(err, "INVALID_REQUEST"):
					return "That crate opening is outside this server's configured limits. No items were changed.", nil
				case isIdempotencyConflict(err):
					return "That interaction ID was already used for a different crate opening.", nil
				case isTransactionConflict(err):
					return "The inventory changed at the same time. Please retry the same interaction; no duplicate opening was recorded.", nil
				case isRemoteErrorCode(err, "COMMIT_UNKNOWN"):
					return "NekoDB could not confirm whether the crates were opened. Please don't submit a new opening until this interaction is reconciled.", nil
				case err != nil:
					return "I couldn't confirm that crate opening. Your inventory will only change if NekoDB recorded the result.", nil
				}
				rewards := make([]string, 0, len(opened.Rewards))
				for _, reward := range opened.Rewards {
					rewards = append(rewards, fmt.Sprintf("%s × %d", reward.Name, reward.Count))
				}
				prefix := "You opened"
				if duplicate || opened.Opened != amount {
					prefix = "That opening is already recorded"
				}
				return fmt.Sprintf("%s %d %s and found %s.", prefix, opened.Opened, opened.CrateName, strings.Join(rewards, ", ")), nil
			}}); err != nil {
			return nil, err
		}
	}
	if shop, ok := database.(RoyalShopDatabase); ok {
		if catalogAvailable {
			if err := registry.Register(Definition{Name: "shop", Description: "Browse the Neko Coins catalog.", Ephemeral: true,
				Options: []OptionDefinition{{Name: "page", Description: "Catalog page number.", Type: OptionString, Required: false}},
				Handler: func(ctx context.Context, args []string) (string, error) {
					if len(args) > 1 {
						return "Use the shop with an optional page number.", nil
					}
					invocation, valid := InvocationFromContext(ctx)
					if !valid || invocation.GuildID == "" || invocation.UserID == "" {
						return "The Neko Coins shop is available only in a server.", nil
					}
					page := 1
					if len(args) == 1 && args[0] != "" {
						parsed, parseErr := strconv.Atoi(args[0])
						if parseErr != nil || parsed < 1 || parsed > 8 {
							return "Choose a shop page from 1 to 8.", nil
						}
						page = parsed
					}
					products, err := catalogDB.Catalog(ctx, invocation.GuildID, invocation.UserID, invocation.RequestID)
					if err != nil || len(products) > 64 {
						return "I couldn't load the Neko Coins catalog right now.", nil
					}
					if len(products) == 0 {
						return "No boutique pieces are available in the active collection right now.", nil
					}
					for _, product := range products {
						if !validCatalogProduct(product) {
							return "The Neko Coins catalog is unavailable because an item is invalid.", nil
						}
					}
					const pageSize = 8
					pageCount := (len(products) + pageSize - 1) / pageSize
					if page > pageCount {
						return fmt.Sprintf("The Neko Coins catalog has %d page(s). Choose a page from 1 to %d.", pageCount, pageCount), nil
					}
					start := (page - 1) * pageSize
					end := start + pageSize
					if end > len(products) {
						end = len(products)
					}
					var response strings.Builder
					fmt.Fprintf(&response, "Neko Coins Shop — page %d/%d\n", page, pageCount)
					for _, product := range products[start:end] {
						collection := ""
						if product.CollectionID != "" {
							collection = " · " + product.CollectionID + " collection"
						}
						if product.StockLimit == 0 {
							fmt.Fprintf(&response, "**%s** (`%s`) — %d Neko Coins%s\n", product.Name, product.ID, product.Price, collection)
						} else if product.RemainingStock == 0 {
							fmt.Fprintf(&response, "**%s** (`%s`) — sold out%s\n", product.Name, product.ID, collection)
						} else {
							fmt.Fprintf(&response, "**%s** (`%s`) — %d Neko Coins · %d left%s\n", product.Name, product.ID, product.Price, product.RemainingStock, collection)
						}
						if !appendCatalogPreview(&response, product) {
							return "The configured catalog is too large to display safely.", nil
						}
					}
					return strings.TrimSpace(response.String()), nil
				}}); err != nil {
				return nil, err
			}
			if err := registry.Register(Definition{Name: "nail-catalog", Description: "Browse configured Neko Nail Studio designs.", Ephemeral: true,
				Options: []OptionDefinition{{Name: "page", Description: "Nail design page number.", Type: OptionString, Required: false}},
				Handler: func(ctx context.Context, args []string) (string, error) {
					if len(args) > 1 {
						return "Use the nail catalog with an optional page number.", nil
					}
					invocation, valid := InvocationFromContext(ctx)
					if !valid || invocation.GuildID == "" || invocation.UserID == "" {
						return "The Neko Nail Studio is available only in a server.", nil
					}
					page := 1
					if len(args) == 1 && args[0] != "" {
						parsed, parseErr := strconv.Atoi(args[0])
						if parseErr != nil || parsed < 1 || parsed > 8 {
							return "Choose a nail catalog page from 1 to 8.", nil
						}
						page = parsed
					}
					products, err := catalogDB.Catalog(ctx, invocation.GuildID, invocation.UserID, invocation.RequestID)
					if err != nil {
						slog.WarnContext(ctx, "NekoDB catalog request failed", "command", "nail-catalog", "error_class", safeEconomyErrorClass(err))
						return "I couldn't load the Neko Nail Studio right now.", nil
					}
					if len(products) > 64 {
						slog.WarnContext(ctx, "NekoDB catalog response exceeded display limit", "command", "nail-catalog", "product_count", len(products))
						return "I couldn't load the Neko Nail Studio right now.", nil
					}
					designs := make([]catalog.Product, 0, len(products))
					for _, product := range products {
						if !validCatalogProduct(product) {
							return "The nail catalog is unavailable because an item is invalid.", nil
						}
						if product.Category == "nails" {
							designs = append(designs, product)
						}
					}
					if len(designs) == 0 {
						return "The Neko Nail Studio has no designs configured in this server yet.", nil
					}
					const pageSize = 6
					pageCount := (len(designs) + pageSize - 1) / pageSize
					if page > pageCount {
						return fmt.Sprintf("The nail catalog has %d page(s). Choose a page from 1 to %d.", pageCount, pageCount), nil
					}
					start, end := (page-1)*pageSize, page*pageSize
					if end > len(designs) {
						end = len(designs)
					}
					var response strings.Builder
					fmt.Fprintf(&response, "Neko Nail Studio — page %d/%d\n", page, pageCount)
					for _, product := range designs[start:end] {
						design := product.NailDesign
						stock := fmt.Sprintf("%d Neko Coins", product.Price)
						if product.StockLimit > 0 {
							stock += fmt.Sprintf(" · %d left", product.RemainingStock)
						}
						fmt.Fprintf(&response, "**%s** (`%s`) — %s\n%s · %s length · %s · %s · %s · %s\n",
							product.Name, product.ID, stock, strings.Join(design.Colors, "/"), design.Length, design.Shape,
							design.Design, design.Finish, design.Rarity)
						if design.Season != "" {
							fmt.Fprintf(&response, "Season: %s\n", design.Season)
						}
						if !appendCatalogPreview(&response, product) {
							return "The configured nail catalog is too large to display safely.", nil
						}
					}
					return strings.TrimSpace(response.String()), nil
				}}); err != nil {
				return nil, err
			}
		}
		buyAutocomplete := AutocompleteHandler(nil)
		if catalogAvailable {
			buyAutocomplete = func(ctx context.Context, invocation Invocation, option, query string) ([]AutocompleteChoice, error) {
				if option != "item" {
					return nil, nil
				}
				products, err := catalogDB.Catalog(ctx, invocation.GuildID, invocation.UserID, invocation.RequestID)
				if err != nil {
					return nil, err
				}
				if len(products) > 64 {
					return nil, errors.New("catalog exceeds the bounded autocomplete limit")
				}
				query = strings.ToLower(strings.TrimSpace(query))
				choices := make([]AutocompleteChoice, 0, 25)
				for _, product := range products {
					if !validCatalogProduct(product) || (product.StockLimit > 0 && product.RemainingStock == 0) {
						continue
					}
					if query != "" && !strings.Contains(strings.ToLower(product.Name), query) && !strings.Contains(product.ID, query) {
						continue
					}
					choices = append(choices, AutocompleteChoice{Name: fmt.Sprintf("%s — %d Neko Coins", product.Name, product.Price), Value: product.ID})
					if len(choices) == 25 {
						break
					}
				}
				return choices, nil
			}
		}
		if err := registry.Register(Definition{Name: "buy", Description: "Buy a catalog item with Neko Coins.", Ephemeral: true,
			Options:      []OptionDefinition{{Name: "item", Description: "Configured catalog item ID.", Type: OptionString, Required: true, Autocomplete: catalogAvailable}},
			Autocomplete: buyAutocomplete,
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 1 {
					return "Choose one item from the configured Neko Coins catalog.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "The Neko Coins shop is available only in a server.", nil
				}
				name, price, balance, quantity, duplicate, err := shop.Purchase(ctx, invocation.GuildID, invocation.UserID, args[0], invocation.RequestID)
				var insufficient InsufficientFundsError
				if errors.As(err, &insufficient) && insufficient.IsInsufficientFunds() {
					return "Your wallet does not have enough Neko Coins for that item.", nil
				}
				var soldOut SoldOutError
				if errors.As(err, &soldOut) && soldOut.IsItemSoldOut() {
					return "That limited boutique piece has sold out in this server.", nil
				}
				if isTransactionConflict(err) {
					return "A wallet update happened at the same time. Please retry; this purchase was not recorded.", nil
				}
				if err != nil {
					slog.WarnContext(ctx, "NekoDB economy operation failed", "command", "buy", "error_class", safeEconomyErrorClass(err))
					if isRemoteErrorCode(err, "COMMIT_UNKNOWN") || isIdempotencyConflict(err) {
						return "I couldn't confirm whether that purchase was recorded. Check your wallet and inventory before buying it again.", nil
					}
					return "I couldn't complete that purchase right now.", nil
				}
				if duplicate {
					return fmt.Sprintf("That purchase was already recorded: %s. Reference: `%s`. Your balance is %d Neko Coins.",
						name, invocation.RequestID, balance), nil
				}
				return fmt.Sprintf("Purchased %s for %d Neko Coins. Reference: `%s`. Your balance is %d, and you now own %d.",
					name, price, invocation.RequestID, balance, quantity), nil
			}}); err != nil {
			return nil, err
		}
		if err := registry.Register(Definition{Name: "inventory", Description: "Show your Neko Coins inventory in this server.", Ephemeral: true,
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 0 {
					return "Use this command without extra arguments.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" {
					return "Inventories are available only in a server.", nil
				}
				items, err := shop.Inventory(ctx, invocation.GuildID, invocation.UserID)
				if err != nil {
					return "I couldn't read your inventory right now.", nil
				}
				if len(items) == 0 {
					return "Your inventory is empty. The Neko Coins shop is ready when you are.", nil
				}
				var response strings.Builder
				response.WriteString("Your Neko Coins inventory:\n")
				itemIDs := make([]string, 0, len(items))
				for itemID := range items {
					itemIDs = append(itemIDs, itemID)
				}
				sort.Strings(itemIDs)
				for _, itemID := range itemIDs {
					fmt.Fprintf(&response, "`%s` × %d\n", itemID, items[itemID])
					if response.Len() > 1800 {
						return "Your inventory is too large to display in one Discord response.", nil
					}
				}
				return strings.TrimSpace(response.String()), nil
			}}); err != nil {
			return nil, err
		}
	}
	if market, ok := database.(MarketplaceDatabase); ok {
		if err := registry.Register(Definition{Name: "market", Description: "Trade owned boutique pieces with members in this server.", Ephemeral: true,
			Subcommands: []SubcommandDefinition{
				{Name: "browse", Description: "Browse active member listings.", Options: []OptionDefinition{{Name: "cursor", Description: "Continue after a listing ID.", Type: OptionString}}},
				{Name: "list", Description: "Place an owned item in escrow for sale.", Options: []OptionDefinition{
					{Name: "item", Description: "Configured boutique item ID.", Type: OptionString, Required: true},
					{Name: "quantity", Description: "How many copies to list (1–10000).", Type: OptionString, Required: true},
					{Name: "price", Description: "Neko Coins per copy.", Type: OptionString, Required: true},
				}},
				{Name: "buy", Description: "Buy an active member listing.", Options: []OptionDefinition{
					{Name: "listing", Description: "Listing ID shown by market browse.", Type: OptionString, Required: true},
					{Name: "quantity", Description: "How many copies to buy.", Type: OptionString, Required: true},
				}},
				{Name: "cancel", Description: "Cancel your listing and return its remaining items.", Options: []OptionDefinition{
					{Name: "listing", Description: "Your active listing ID.", Type: OptionString, Required: true},
				}},
			},
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) == 0 {
					return "Choose browse, list, buy, or cancel for the server marketplace.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || !discordUserIDPattern.MatchString(invocation.GuildID) || !discordUserIDPattern.MatchString(invocation.UserID) || invocation.RequestID == "" {
					return "The member marketplace is available only inside a server.", nil
				}
				action := args[0]
				call := func(cursor, itemID, listingID string, quantity, unitPrice int64) (nekodbv1.CommandResult, error) {
					idempotencyKey := ""
					if action != "browse" {
						if len(invocation.RequestID) > 57 {
							return nekodbv1.CommandResult{}, ErrInvalidCommand
						}
						idempotencyKey = "market-" + invocation.RequestID
					}
					return market.Marketplace(ctx, invocation.GuildID, invocation.UserID, action, cursor, itemID, listingID,
						quantity, unitPrice, invocation.RequestID, idempotencyKey)
				}
				switch action {
				case "browse":
					if len(args) > 2 || len(args) == 2 && args[1] != "" && !validMarketCursor(args[1]) {
						return "Use market browse with an optional next-page cursor.", nil
					}
					cursor := ""
					if len(args) == 2 {
						cursor = args[1]
					}
					result, err := call(cursor, "", "", 0, 0)
					if err != nil {
						return marketplaceFailure(err), nil
					}
					if len(result.MarketListings) == 0 {
						return "No active member listings are available in this server right now.", nil
					}
					var response strings.Builder
					response.WriteString("Member marketplace — this server\n")
					for _, listing := range result.MarketListings {
						fmt.Fprintf(&response, "`%s` · **%s** (`%s`) × %d — %d Neko Coins each · seller `%s`\n",
							listing.ID, listing.Name, listing.ItemID, listing.Quantity, listing.UnitPrice, listing.SellerID)
					}
					if result.MarketMore {
						fmt.Fprintf(&response, "Next page: `/market browse cursor:%s`", result.MarketCursor)
					}
					if response.Len() > 1850 {
						return "The marketplace page is too large to display safely. Please contact an administrator.", nil
					}
					return strings.TrimSpace(response.String()), nil
				case "list":
					if len(args) != 4 || !catalogIDPattern.MatchString(args[1]) {
						return "Use market list <configured-item-id> <quantity> <price-per-item>.", nil
					}
					quantity, quantityErr := positiveMarketInteger(args[2], 10_000)
					price, priceErr := positiveMarketInteger(args[3], 0)
					if quantityErr != nil || priceErr != nil {
						return "Quantity must be 1–10000, and price must be a positive whole number of Neko Coins.", nil
					}
					result, err := call("", args[1], "", quantity, price)
					if err != nil {
						return marketplaceFailure(err), nil
					}
					if result.MarketListing == nil {
						return "NekoDB returned an incomplete listing result; no marketplace success is assumed.", nil
					}
					listing := result.MarketListing.Listing
					return fmt.Sprintf("Listed %d × %s for %d Neko Coins each. Listing ID: `%s`. The items are held safely in marketplace escrow until purchase or cancellation.",
						listing.Quantity, listing.Name, listing.UnitPrice, listing.ID), nil
				case "buy":
					if len(args) != 3 || !validMarketID(args[1]) {
						return "Use market buy <listing-id> <quantity>.", nil
					}
					quantity, quantityErr := positiveMarketInteger(args[2], 10_000)
					if quantityErr != nil {
						return "Choose a quantity from 1 to 10000.", nil
					}
					result, err := call("", "", args[1], quantity, 0)
					if err != nil {
						return marketplaceFailure(err), nil
					}
					purchase := result.MarketPurchase
					if purchase == nil {
						return "NekoDB returned an incomplete purchase result; no marketplace success is assumed.", nil
					}
					return fmt.Sprintf("Purchased %d × %s for %d Neko Coins. Your wallet now holds %d.",
						purchase.Quantity, purchase.Name, purchase.Total, purchase.BuyerBalance), nil
				case "cancel":
					if len(args) != 2 || !validMarketID(args[1]) {
						return "Use market cancel <listing-id>.", nil
					}
					result, err := call("", "", args[1], 0, 0)
					if err != nil {
						return marketplaceFailure(err), nil
					}
					if result.MarketListing == nil || !result.MarketListing.Cancelled {
						return "NekoDB returned an incomplete cancellation result; no marketplace success is assumed.", nil
					}
					return fmt.Sprintf("Listing `%s` is cancelled; its remaining %d × %s have returned to your inventory.",
						result.MarketListing.Listing.ID, result.MarketListing.Listing.Quantity, result.MarketListing.Listing.Name), nil
				default:
					return "Choose market browse, list, buy, or cancel.", nil
				}
			}}); err != nil {
			return nil, err
		}
	}
	if stockMarket, ok := database.(StockMarketDatabase); ok {
		if err := registerStockMarketCommands(registry, stockMarket); err != nil {
			return nil, err
		}
	}
	if crypto, ok := database.(CryptoDatabase); ok {
		if err := registerCryptoCommands(registry, crypto); err != nil {
			return nil, err
		}
	}
	if wardrobe, ok := database.(WardrobeDatabase); ok {
		if err := registry.Register(Definition{Name: "wardrobe", Description: "Show the cosmetics you are wearing in this server.", Ephemeral: true,
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 0 {
					return "Use wardrobe without extra arguments.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" {
					return "Your wardrobe is available inside a server.", nil
				}
				items, err := wardrobe.Wardrobe(ctx, invocation.GuildID, invocation.UserID)
				if err != nil {
					return "I couldn't read your wardrobe right now.", nil
				}
				if len(items) == 0 {
					return "Your wardrobe is waiting for its first boutique piece.", nil
				}
				var response strings.Builder
				response.WriteString("Your Neko Boutique wardrobe:\n")
				for _, item := range items {
					fmt.Fprintf(&response, "**%s** — `%s` (`%s`)\n", item.Slot, item.Name, item.ItemID)
					if response.Len() > 1700 {
						return "Your wardrobe is too large to display in one response.", nil
					}
				}
				return strings.TrimSpace(response.String()), nil
			}}); err != nil {
			return nil, err
		}
		if err := registry.Register(Definition{Name: "equip", Description: "Wear a cosmetic item you own in this server.", Ephemeral: true,
			Options: []OptionDefinition{{Name: "slot", Description: "Wardrobe slot, such as head or shoes.", Type: OptionString, Required: true},
				{Name: "item", Description: "Owned boutique item ID.", Type: OptionString, Required: true}},
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 2 || !wardrobeSlotPattern.MatchString(args[0]) || !catalogIDPattern.MatchString(args[1]) {
					return "Choose a valid wardrobe slot and an item ID from your inventory.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Cosmetic equipment can only be changed inside a server.", nil
				}
				item, duplicate, err := wardrobe.SetWardrobeSlot(ctx, invocation.GuildID, invocation.UserID,
					args[0], args[1], invocation.RequestID)
				var notOwned itemNotOwned
				if errors.As(err, &notOwned) && notOwned.IsItemNotOwned() {
					return "You need to own that boutique piece in this server before wearing it.", nil
				}
				if err != nil {
					return "I couldn't update your wardrobe right now.", nil
				}
				if duplicate {
					return fmt.Sprintf("That wardrobe change was already recorded: **%s** is in your **%s** slot.", item.Name, item.Slot), nil
				}
				return fmt.Sprintf("Your **%s** slot now features **%s**. Lovely choice.", item.Slot, item.Name), nil
			}}); err != nil {
			return nil, err
		}
		if err := registry.Register(Definition{Name: "unequip", Description: "Clear one cosmetic wardrobe slot.", Ephemeral: true,
			Options: []OptionDefinition{{Name: "slot", Description: "Wardrobe slot to clear.", Type: OptionString, Required: true}},
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 1 || !wardrobeSlotPattern.MatchString(args[0]) {
					return "Choose a valid wardrobe slot to clear.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Cosmetic equipment can only be changed inside a server.", nil
				}
				item, duplicate, err := wardrobe.SetWardrobeSlot(ctx, invocation.GuildID, invocation.UserID,
					args[0], "", invocation.RequestID)
				if err != nil {
					return "I couldn't update your wardrobe right now.", nil
				}
				if duplicate {
					return fmt.Sprintf("The **%s** slot was already cleared.", item.Slot), nil
				}
				return fmt.Sprintf("Your **%s** slot is clear and ready for another look.", item.Slot), nil
			}}); err != nil {
			return nil, err
		}
		if err := registry.Register(Definition{Name: "nails", Description: "Show the nail design you are wearing in this server.", Ephemeral: true,
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 0 {
					return "Use nails without extra arguments.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" {
					return "Your nail studio is available inside a server.", nil
				}
				items, err := wardrobe.Wardrobe(ctx, invocation.GuildID, invocation.UserID)
				if err != nil {
					return "I couldn't read your nail design right now.", nil
				}
				for _, item := range items {
					if item.Slot == "nails" {
						return fmt.Sprintf("Your current nail design is **%s** (`%s`).", item.Name, item.ItemID), nil
					}
				}
				return "Your nail studio is ready for its first design. Use **nail-set** with an owned nail design ID.", nil
			}}); err != nil {
			return nil, err
		}
		if err := registry.Register(Definition{Name: "nail-set", Description: "Wear a nail design you own in this server.", Ephemeral: true,
			Options: []OptionDefinition{{Name: "item", Description: "Owned nail design item ID.", Type: OptionString, Required: true}},
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 1 || !catalogIDPattern.MatchString(args[0]) {
					return "Choose a valid nail design ID from your inventory.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Nail designs can only be changed inside a server.", nil
				}
				item, duplicate, err := wardrobe.SetWardrobeSlot(ctx, invocation.GuildID, invocation.UserID,
					"nails", args[0], invocation.RequestID)
				var notOwned itemNotOwned
				if errors.As(err, &notOwned) && notOwned.IsItemNotOwned() {
					return "You need to own that nail design in this server before wearing it.", nil
				}
				if err != nil {
					return "I couldn't update your nail design right now.", nil
				}
				if duplicate {
					return fmt.Sprintf("That nail design was already set to **%s**.", item.Name), nil
				}
				return fmt.Sprintf("Your nails now feature **%s**. Lovely choice.", item.Name), nil
			}}); err != nil {
			return nil, err
		}
		if err := registry.Register(Definition{Name: "nail-clear", Description: "Clear your equipped nail design in this server.", Ephemeral: true,
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 0 {
					return "Use nail-clear without extra arguments.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Nail designs can only be changed inside a server.", nil
				}
				_, duplicate, err := wardrobe.SetWardrobeSlot(ctx, invocation.GuildID, invocation.UserID,
					"nails", "", invocation.RequestID)
				if err != nil {
					return "I couldn't clear your nail design right now.", nil
				}
				if duplicate {
					return "Your nail design was already clear.", nil
				}
				return "Your nail design is clear and ready for another look.", nil
			}}); err != nil {
			return nil, err
		}
	}
	if presets, ok := database.(WardrobePresetDatabase); ok {
		if err := registry.Register(Definition{Name: "outfit-save", Description: "Save your current Neko Boutique outfit.", Ephemeral: true,
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 1 || !presetNamePattern.MatchString(args[0]) {
					return "Choose a short lowercase name for this outfit.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Outfit presets are available inside a server.", nil
				}
				duplicate, err := presets.SaveWardrobePreset(ctx, invocation.GuildID, invocation.UserID, args[0], invocation.RequestID)
				if err != nil {
					return "I couldn't save that outfit right now.", nil
				}
				if duplicate {
					return fmt.Sprintf("The **%s** outfit was already saved.", args[0]), nil
				}
				return fmt.Sprintf("Saved your current look as **%s**.", args[0]), nil
			}}); err != nil {
			return nil, err
		}
		if err := registry.Register(Definition{Name: "outfit-list", Description: "List your saved outfits in this server.", Ephemeral: true,
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 0 {
					return "Use this command without extra arguments.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" {
					return "Outfit presets are available inside a server.", nil
				}
				items, err := presets.WardrobePresets(ctx, invocation.GuildID, invocation.UserID)
				if err != nil {
					return "I couldn't read your saved outfits right now.", nil
				}
				if len(items) == 0 {
					return "You haven't saved an outfit yet. Save your current look with **outfit-save**.", nil
				}
				var response strings.Builder
				response.WriteString("Your saved Neko Boutique outfits:")
				for _, item := range items {
					fmt.Fprintf(&response, "\n• **%s** — %d pieces", item.Name, len(item.Items))
				}
				return response.String(), nil
			}}); err != nil {
			return nil, err
		}
		if err := registry.Register(Definition{Name: "outfit", Description: "Apply one of your saved outfits.", Ephemeral: true,
			Options: []OptionDefinition{{Name: "preset", Description: "Name of the saved outfit.", Type: OptionString, Required: true}},
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 1 || !presetNamePattern.MatchString(args[0]) {
					return "Choose a saved outfit name using lowercase letters, numbers, hyphens, or underscores.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Outfit presets are available inside a server.", nil
				}
				items, duplicate, err := presets.ApplyWardrobePreset(ctx, invocation.GuildID, invocation.UserID, args[0], invocation.RequestID)
				var missing presetNotFound
				if errors.As(err, &missing) && missing.IsPresetNotFound() {
					return "I couldn't find that saved outfit in this server.", nil
				}
				if err != nil {
					return "I couldn't apply that outfit. Check that you still own each piece.", nil
				}
				if duplicate {
					return fmt.Sprintf("That **%s** outfit was already applied.", args[0]), nil
				}
				unit := "pieces"
				if len(items) == 1 {
					unit = "piece"
				}
				return fmt.Sprintf("Applied **%s** with %d wardrobe %s.", args[0], len(items), unit), nil
			}}); err != nil {
			return nil, err
		}
		if err := registry.Register(Definition{Name: "outfit-delete", Description: "Delete one of your saved outfits.", Ephemeral: true,
			Options: []OptionDefinition{{Name: "preset", Description: "Name of the saved outfit.", Type: OptionString, Required: true}},
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 1 || !presetNamePattern.MatchString(args[0]) {
					return "Choose a saved outfit name to delete.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Outfit presets are available inside a server.", nil
				}
				_, err := presets.DeleteWardrobePreset(ctx, invocation.GuildID, invocation.UserID, args[0], invocation.RequestID)
				var missing presetNotFound
				if errors.As(err, &missing) && missing.IsPresetNotFound() {
					return "I couldn't find that saved outfit in this server.", nil
				}
				if err != nil {
					return "I couldn't delete that saved outfit right now.", nil
				}
				return fmt.Sprintf("Removed the saved **%s** outfit.", args[0]), nil
			}}); err != nil {
			return nil, err
		}
	}
	if transformations, ok := database.(TransformationDatabase); ok {
		variants := []string{"mooncat", "sakura", "midnight", "snowbell"}
		if err := registry.Register(Definition{Name: "transform", Description: "Choose a temporary cosmetic Neko look.", Ephemeral: true,
			Options: []OptionDefinition{{Name: "variant", Description: "A look ID or random.", Type: OptionString, Required: true}},
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 1 {
					return "Choose one look ID or use **random**.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Temporary looks are available only from your own server account.", nil
				}
				choice := strings.ToLower(args[0])
				if choice == "random" {
					digest := sha256.Sum256([]byte(invocation.RequestID))
					choice = variants[int(digest[0])%len(variants)]
				}
				if !catalogIDPattern.MatchString(choice) {
					return "Choose a configured look ID or **random**.", nil
				}
				look, active, duplicate, err := transformations.Transformation(ctx, invocation.GuildID, invocation.UserID, "set", choice, invocation.RequestID)
				if err != nil {
					return "I couldn't save your Neko look right now. Please check that this look is configured.", nil
				}
				if duplicate && !active {
					return "That request was already processed, and its temporary look has expired. Use a fresh **transform random** request for another look.", nil
				}
				if !active || look.Variant != choice {
					return "NekoDB returned an incomplete look; nothing has been confirmed.", nil
				}
				if duplicate {
					return fmt.Sprintf("Your **%s** look was already saved and remains temporary.", choice), nil
				}
				return fmt.Sprintf("A lovely change! Your **%s** look is ready for one hour. Use **restore-look** any time to return to your usual style. ✧", choice), nil
			}}); err != nil {
			return nil, err
		}
		if err := registry.Register(Definition{Name: "nekoprofile", Description: "View your current temporary Neko look.", Ephemeral: true,
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 0 {
					return "Use this command without extra arguments.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" {
					return "Your Neko look is available inside a server.", nil
				}
				look, active, _, err := transformations.Transformation(ctx, invocation.GuildID, invocation.UserID, "profile", "", "")
				if err != nil {
					return "I couldn't read your Neko profile right now.", nil
				}
				if !active {
					return "You are in your usual look right now. Try **transform random** for a temporary style.", nil
				}
				return fmt.Sprintf("Your **%s** Neko look has **%s** ears, a **%s** tail, and a **%s** outfit. It ends <t:%d:R>.", look.Variant, look.Ears, look.Tail, look.Outfit, look.ExpiresAt.Unix()), nil
			}}); err != nil {
			return nil, err
		}
		if err := registry.Register(Definition{Name: "restore-look", Description: "End your temporary Neko look.", Ephemeral: true,
			Handler: func(ctx context.Context, args []string) (string, error) {
				if len(args) != 0 {
					return "Use this command without extra arguments.", nil
				}
				invocation, valid := InvocationFromContext(ctx)
				if !valid || invocation.GuildID == "" || invocation.UserID == "" || invocation.RequestID == "" {
					return "Your look can be restored from your own server account.", nil
				}
				_, _, duplicate, err := transformations.Transformation(ctx, invocation.GuildID, invocation.UserID, "restore", "", invocation.RequestID)
				if err != nil {
					return "I couldn't restore your usual look right now.", nil
				}
				if duplicate {
					return "Your usual look was already restored.", nil
				}
				return "Your usual look is back. A graceful return, nya~", nil
			}}); err != nil {
			return nil, err
		}
	}
	if err := registry.Register(Definition{Name: "help", Description: "Browse Neko-Tori commands.",
		Options: []OptionDefinition{
			{Name: "category", Description: "Command category to browse.", Type: OptionString, Choices: helpCategoryChoices},
			{Name: "page", Description: "Command guide page number.", Type: OptionString},
		},
		Handler: func(_ context.Context, args []string) (string, error) {
			category, pageText := "all", ""
			page := 1
			if len(args) > 2 {
				return "Use help with an optional category and page number.", nil
			}
			if len(args) == 1 && args[0] != "" {
				if _, err := strconv.Atoi(args[0]); err == nil {
					pageText = args[0]
				} else {
					category = args[0]
				}
			}
			if len(args) == 2 {
				if args[0] != "" {
					category = args[0]
				}
				pageText = args[1]
			}
			if !validHelpCategory(category) {
				return "Choose a help category from all, essentials, economy, boutique, music, moderation, modmail, styles, or social.", nil
			}
			if pageText != "" {
				parsed, err := strconv.Atoi(pageText)
				if err != nil || parsed < 1 || parsed > 99 {
					return "Choose a command guide page from 1 to 99.", nil
				}
				page = parsed
			}
			return renderHelpPage(registry, category, page), nil
		}}); err != nil {
		return nil, err
	}
	return registry, nil
}

func supportsExperienceProfile(database any) bool {
	_, ok := database.(ExperienceProfileDatabase)
	return ok
}

func supportsAchievements(database any) bool {
	_, ok := database.(AchievementDatabase)
	return ok
}

func readMilestoneProfile(ctx context.Context, database any, guildID, userID string) (int64, uint64, int64, uint64, error) {
	if progress, ok := database.(BankProgressDatabase); ok {
		wallet, _, streak, xp, level, err := progress.BankProgress(ctx, guildID, userID)
		return wallet, streak, xp, level, err
	}
	if progress, ok := database.(ExperienceProfileDatabase); ok {
		return progress.Progress(ctx, guildID, userID)
	}
	return 0, 0, 0, 0, ErrInvalidCommand
}

func validHelpCategory(category string) bool {
	for _, choice := range helpCategoryChoices {
		if choice.Value == category {
			return true
		}
	}
	return false
}

// HelpCategories returns the fixed categories exposed by the command guide.
func HelpCategories() []OptionChoice {
	return append([]OptionChoice(nil), helpCategoryChoices...)
}

// ValidHelpCategory reports whether a category is supported by the command guide.
func ValidHelpCategory(category string) bool { return validHelpCategory(category) }

func helpCategoryFor(command string) string {
	switch command {
	case "daily", "weekly", "work", "upgrade", "firma", "firmen", "immobilie", "rig", "strom", "fishing", "mining", "crime", "rob", "slots", "opencrates", "balance", "profile", "achievements", "career", "wallet-history", "wallet-audit", "pay", "bank", "kredit", "deposit", "withdraw", "timezone", "börse", "dividende", "invest", "crypto":
		return "economy"
	case "coinflip", "rockpaperscissors", "8ball", "trivia", "blackjack", "outbreak":
		return "games"
	case "shop", "buy", "refund", "inventory", "market", "wardrobe", "equip", "unequip", "nails", "nail-catalog", "nail-set", "nail-clear", "outfit-save", "outfit-list", "outfit", "outfit-delete", "collection":
		return "boutique"
	case "play", "pause", "resume", "stop", "skip", "queue", "nowplaying", "volume", "shuffle", "repeat", "seek", "remove", "move", "clear", "leave", "soundboard":
		return "music"
	case "warn", "timeout", "kick", "ban", "unban", "cases", "case-resolve", "case-reconcile", "automod":
		return "moderation"
	case "modmail":
		return "modmail"
	case "transform", "nekoprofile", "restore-look":
		return "styles"
	case "social", "questionoftheday", "afk", "birthday", "suggestion", "wateratree":
		return "social"
	case "remindme":
		return "essentials"
	default:
		return "essentials"
	}
}

func renderHelpPage(registry *Registry, category string, page int) string {
	if registry == nil {
		return "The command guide is unavailable right now."
	}
	names := registry.Names()
	filtered := names[:0]
	for _, name := range names {
		if name != "help" && (category == "all" || helpCategoryFor(name) == category) {
			filtered = append(filtered, name)
		}
	}
	const pageSize = 8
	pageCount := (len(filtered) + pageSize - 1) / pageSize
	if pageCount == 0 {
		pageCount = 1
	}
	if page < 1 || page > pageCount {
		return fmt.Sprintf("The %s command guide has %d page(s). Choose a page from 1 to %d.", category, pageCount, pageCount)
	}
	start := (page - 1) * pageSize
	end := min(start+pageSize, len(filtered))
	var response strings.Builder
	fmt.Fprintf(&response, "Neko-Tori Command Guide — %s — page %d/%d\n", category, page, pageCount)
	for _, name := range filtered[start:end] {
		definition, ok := registry.Definition(name)
		if !ok {
			continue
		}
		fmt.Fprintf(&response, "**/%s** — %s\n", name, definition.Description)
		if len(definition.Subcommands) > 0 {
			response.WriteString("  ")
			for index, subcommand := range definition.Subcommands {
				if index > 0 {
					response.WriteString(" · ")
				}
				fmt.Fprintf(&response, "`/%s %s`", name, subcommand.Name)
			}
			response.WriteByte('\n')
		}
	}
	response.WriteString("Use slash commands, `nya!<command>`, or mention Neko-Tori with a command.")
	return strings.TrimSpace(response.String())
}

// AwardMessageExperience records one eligible server message outside the
// gateway callback. Cooldown and idempotency are enforced by NekoDB.
func (r *Registry) AwardMessageExperience(ctx context.Context, invocation Invocation) error {
	if r == nil || r.experience == nil || ctx == nil || invocation.GuildID == "" ||
		invocation.UserID == "" || invocation.RequestID == "" {
		return nil
	}
	err := r.experience(ctx, invocation.GuildID, invocation.UserID, invocation.RequestID)
	var cooldown CooldownError
	if errors.As(err, &cooldown) && cooldown.IsCooldown() {
		return nil
	}
	var unconfigured unconfiguredExperience
	if errors.As(err, &unconfigured) && unconfigured.IsUnconfigured() {
		return nil
	}
	return err
}

// MessageExperienceEnabled reports whether the connected database supports XP awards.
func (r *Registry) MessageExperienceEnabled() bool { return r != nil && r.experience != nil }

func normalizeUserID(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "<@!") && strings.HasSuffix(value, ">") {
		value = strings.TrimSuffix(strings.TrimPrefix(value, "<@!"), ">")
	} else if strings.HasPrefix(value, "<@") && strings.HasSuffix(value, ">") {
		value = strings.TrimSuffix(strings.TrimPrefix(value, "<@"), ">")
	}
	if !discordUserIDPattern.MatchString(value) {
		return ""
	}
	return value
}

func normalizeChannelID(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "<#") && strings.HasSuffix(value, ">") {
		value = strings.TrimSuffix(strings.TrimPrefix(value, "<#"), ">")
	}
	if !discordUserIDPattern.MatchString(value) {
		return ""
	}
	return value
}
