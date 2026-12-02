package database

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Reina-Kousaka1/Neko-Tori/internal/commands"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/config"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/moderation"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/persona"
	"github.com/Reina-Kousaka1/Neko-Tori/internal/testutil/privatefile"
	nekodbclient "github.com/Reina-Kousaka1/NekoDB/client"
	nekodbcommand "github.com/Reina-Kousaka1/NekoDB/command"
	nekodbeconomy "github.com/Reina-Kousaka1/NekoDB/economy"
	nekodbv1 "github.com/Reina-Kousaka1/NekoDB/protocol/v1"
	nekodbserver "github.com/Reina-Kousaka1/NekoDB/server"
	"github.com/Reina-Kousaka1/NekoDB/storage"
	"github.com/bwmarrin/discordgo"
)

type moderationIntegrationStub struct {
	actions []moderation.DiscordAction
}

type closeTrackingRequester struct {
	closed bool
}

type responseRequester struct {
	response nekodbv1.Response
	request  nekodbv1.Request
	err      error
}

type tlsReloadTrackingRequester struct {
	closeTrackingRequester
	caFile, certFile, keyFile string
	reloadErr                 error
}

type testGuildMemberChecker struct{ guildID, userID string }

func TestNekoDBCommandBundleExampleIsCompleteValidAndDisabled(t *testing.T) {
	definitions := loadExampleNekoDBCommandDefinitions(t)
	if len(definitions) == 0 || len(definitions) > 64 {
		t.Fatalf("example contains %d definitions, want 1..64", len(definitions))
	}
	got := make(map[string]bool, len(definitions))
	for _, definition := range definitions {
		if definition.Enabled {
			t.Errorf("example command %q is enabled; example must fail closed", definition.Name)
		}
		if err := nekodbcommand.ValidateDefinition(definition); err != nil {
			t.Errorf("example command %q is invalid: %v", definition.Name, err)
		}
		if got[definition.Name] {
			t.Errorf("duplicate command name %q", definition.Name)
		}
		got[definition.Name] = true
	}
	for _, name := range []string{
		"daily", "weekly", "work", "fishing", "mining", "crime", "rob", "slots", "coinflip", "balance", "profile", "bank", "loan", "bounty", "pay", "buy", "market", "stocks",
		"wardrobe", "transform", "collection", "inventory", "refund", "experience", "moderation-case", "upgrade",
		"modmail", "modmail-transcript", "modmail-outbox", "social", "persona-mention", "career", "achievements",
	} {
		if !got[name] {
			t.Errorf("required Neko-Tori command definition %q is missing", name)
		}
	}
	var companyDefinition *nekodbcommand.Definition
	for i := range definitions {
		if definitions[i].Name == "firma" {
			companyDefinition = &definitions[i]
			break
		}
	}
	if companyDefinition == nil || len(companyDefinition.CompanyAssets) == 0 || companyDefinition.CompanyFoundingCost != 0 {
		t.Fatal("example must configure the multi-company catalog without legacy single-company fields")
	}
}

func loadExampleNekoDBCommandDefinitions(t *testing.T) []nekodbcommand.Definition {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "config", "nekotori-command-definitions.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	var definitions []nekodbcommand.Definition
	if err := decoder.Decode(&definitions); err != nil {
		t.Fatalf("decode command bundle: %v", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		t.Fatalf("command bundle has trailing JSON or invalid suffix: %v", err)
	}
	return definitions
}

func TestNekoDBCommandBundleExampleProvisionsAtomicallyAndSurvivesRestart(t *testing.T) {
	definitions := loadExampleNekoDBCommandDefinitions(t)
	path := filepath.Join(t.TempDir(), "bundle.wal")
	key := []byte("0123456789abcdef0123456789abcdef")
	store, err := storage.Open(path, key)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine, err := nekodbcommand.New(store)
	if err != nil {
		t.Fatal(err)
	}
	duplicate, err := engine.PutDefinitions("nekotori-local", "nekotori", definitions)
	if err != nil || duplicate {
		t.Fatalf("initial example bundle duplicate=%v err=%v", duplicate, err)
	}
	duplicate, err = engine.PutDefinitions("nekotori-local", "nekotori", definitions)
	if err != nil || !duplicate {
		t.Fatalf("bundle replay duplicate=%v err=%v", duplicate, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = storage.Open(path, key)
	if err != nil {
		t.Fatal(err)
	}
	engine, err = nekodbcommand.New(store)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range definitions {
		got, found, err := engine.Definition("nekotori-local", "nekotori", want.Name)
		if err != nil || !found || !reflect.DeepEqual(got, want) {
			t.Errorf("persisted definition %q found=%v got=%+v err=%v", want.Name, found, got, err)
		}
	}
}

func TestNekoDBRuntimePrincipalPolicyIsScopedAndNonAdministrative(t *testing.T) {
	principals := loadExampleNekoDBPrincipals(t)
	principal, ok := principals["nekotori"]
	if !ok || len(principals) != 1 || principal.Role != nekodbserver.RoleApplication ||
		len(principal.Namespaces) != 1 || principal.Namespaces[0] != "nekotori" || len(principal.CommandTargets) != 0 {
		t.Fatalf("runtime principal has unexpected identity or scope: %+v", principals)
	}
	grants := make(map[string]bool, len(principal.Operations))
	for _, operation := range principal.Operations {
		if grants[operation] {
			t.Errorf("duplicate operation grant %q", operation)
		}
		grants[operation] = true
	}
	for _, operation := range []string{
		"capabilities", "health", "readiness", "get", "put", "delete", "command-execute", "moderation-history",
		"moderation-automod", "economy-history", "economy-reconcile", "sorted-set-read", "sorted-set-write",
		"counter-read", "counter-write", "hash-read", "hash-write", "set-read", "set-write", "list-read", "list-write",
		"vector-collection-create", "vector-upsert", "vector-get", "vector-delete", "vector-search",
	} {
		if !grants[operation] {
			t.Errorf("required runtime operation %q is not granted", operation)
		}
	}
	for _, forbidden := range []string{"command-register", "economy-adjust", "stats", "metrics", "backup", "restore"} {
		if grants[forbidden] {
			t.Errorf("runtime principal has forbidden administrative grant %q", forbidden)
		}
	}
}

func loadExampleNekoDBPrincipals(t *testing.T) map[string]nekodbserver.Principal {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "config", "nekodb-principals.example.json"))
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	var principals map[string]nekodbserver.Principal
	if err := decoder.Decode(&principals); err != nil {
		t.Fatalf("decode NekoDB principal policy: %v", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		t.Fatalf("principal policy has trailing JSON or invalid suffix: %v", err)
	}
	return principals
}

func (c *testGuildMemberChecker) IsGuildMember(_ context.Context, guildID, userID string) (bool, error) {
	return guildID == c.guildID && userID == c.userID, nil
}

func (*closeTrackingRequester) Do(context.Context, nekodbv1.Request) (nekodbv1.Response, error) {
	return nekodbv1.Response{}, nil
}

func (r *responseRequester) Do(_ context.Context, request nekodbv1.Request) (nekodbv1.Response, error) {
	r.request = request
	return r.response, r.err
}

func TestMarketplaceAdapterBindsScopeAndIdempotencyAndRejectsBadResults(t *testing.T) {
	const guildID, userID, listingID = "223456789012345678", "323456789012345678",
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	listing := nekodbv1.MarketListing{ID: listingID, GuildID: guildID, SellerID: userID, ItemID: "moon-bow",
		Name: "Moon Bow", UnitPrice: 15, Quantity: 2, CreatedAt: time.Now().UTC()}
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: "interaction-1", OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "market", Kind: "economy.marketplace.v1",
			MarketListing: &nekodbv1.MarketListingResult{Listing: listing}}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	result, err := db.Marketplace(context.Background(), guildID, userID, "list", "", "moon-bow", "", 2, 15,
		"interaction-1", "market-interaction-1")
	if err != nil || result.MarketListing == nil {
		t.Fatalf("market listing result=%+v err=%v", result, err)
	}
	request := requester.request
	if request.Operation != "command-execute" || request.Command != "market" || request.Namespace != "nekotori" ||
		request.GuildID != guildID || request.UserID != userID || request.MarketplaceAction != "list" ||
		request.ItemID != "moon-bow" || request.Quantity != 2 || request.Amount != 15 ||
		request.RequestID != "interaction-1" || request.IdempotencyKey != "market-interaction-1" {
		t.Fatalf("market request was not bound to the interaction and guild: %+v", request)
	}
	for name, malformed := range map[string]nekodbv1.CommandResult{
		"wrong guild":        {Name: "market", Kind: "economy.marketplace.v1", MarketListing: &nekodbv1.MarketListingResult{Listing: func() nekodbv1.MarketListing { value := listing; value.GuildID = "423456789012345678"; return value }()}},
		"wrong command kind": {Name: "market", Kind: "economy.purchase.v1", MarketListing: &nekodbv1.MarketListingResult{Listing: listing}},
		"missing result":     {Name: "market", Kind: "economy.marketplace.v1"},
	} {
		t.Run(name, func(t *testing.T) {
			badRequester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: "interaction-1",
				OK: true, CommandResult: &malformed}}
			badDB, err := newWithRequester("nekotori", badRequester)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := badDB.Marketplace(context.Background(), guildID, userID, "list", "", "moon-bow", "", 2, 15,
				"interaction-1", "market-interaction-1"); !errors.Is(err, ErrInvalidResponse) {
				t.Fatalf("malformed marketplace result error=%v", err)
			}
		})
	}
	if _, err := db.Marketplace(context.Background(), guildID, userID, "browse", "bad-cursor", "", "", 0, 0, "interaction-2", ""); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("malformed browse cursor error=%v", err)
	}
}

func TestUpgradeAdapterValidatesGuildScopeAndIdempotency(t *testing.T) {
	const guildID, userID, requestID, idempotencyKey = "223456789012345678", "323456789012345678", "upgrade-1", "upgrade-key"
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: requestID, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "upgrade", Kind: "economy.upgrade.v1", Upgrade: &nekodbv1.UpgradeResult{
			Action: "buy", GuildID: guildID, UserID: userID, Level: 1, MaxLevel: 5, BonusPerLevelBPS: 500,
			Cost: 250, NextCost: 350, Balance: 750, TransactedAt: time.Now().UTC(), DefinitionVersion: 1}}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	result, duplicate, err := db.Upgrade(context.Background(), guildID, userID, "buy", requestID, idempotencyKey)
	if err != nil || duplicate || result.Level != 1 || result.Cost != 250 {
		t.Fatalf("upgrade result=%+v duplicate=%v err=%v", result, duplicate, err)
	}
	request := requester.request
	if request.Operation != "command-execute" || request.Command != "upgrade" || request.Namespace != "nekotori" ||
		request.GuildID != guildID || request.UserID != userID || request.UpgradeAction != "buy" ||
		request.RequestID != requestID || request.IdempotencyKey != idempotencyKey {
		t.Fatalf("upgrade request scope/idempotency=%+v", request)
	}
	requester.response.CommandResult.Duplicate = true
	if _, duplicate, err = db.Upgrade(context.Background(), guildID, userID, "buy", requestID, idempotencyKey); err != nil || !duplicate {
		t.Fatalf("idempotent replay duplicate=%v err=%v", duplicate, err)
	}
	requester.response.CommandResult.Duplicate = false
	status := *requester.response.CommandResult.Upgrade
	status.Action, status.Cost = "status", 0
	requester.response.CommandResult.Upgrade = &status
	if _, _, err = db.Upgrade(context.Background(), guildID, userID, "status", requestID, ""); err != nil || requester.request.IdempotencyKey != "" {
		t.Fatalf("upgrade status request=%+v err=%v", requester.request, err)
	}
	malformed := status
	malformed.GuildID = "423456789012345678"
	requester.response.CommandResult.Upgrade = &malformed
	if _, _, err = db.Upgrade(context.Background(), guildID, userID, "status", requestID, ""); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("cross-guild upgrade response error=%v", err)
	}
	for _, test := range []struct{ action, key string }{{"buy", ""}, {"status", "unexpected"}, {"invalid", ""}} {
		if _, _, err = db.Upgrade(context.Background(), guildID, userID, test.action, requestID, test.key); !errors.Is(err, ErrInvalidResponse) {
			t.Errorf("invalid upgrade action=%q key=%q error=%v", test.action, test.key, err)
		}
	}
}

func TestCompanyAdapterBindsGuildAndIdempotency(t *testing.T) {
	const guildID, userID, requestID, key = "223456789012345678", "323456789012345678", "company-1", "company-key"
	now := time.Now().UTC()
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: requestID, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "firma", Kind: "economy.company.v1", Company: &nekodbv1.CompanyResult{
			Action: "found", GuildID: guildID, OwnerID: userID, Name: "Moonlight Tea", FoundingCost: 250,
			Balance: 750, FoundedAt: now, NextCollectionAt: now, DefinitionVersion: 1}}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	result, duplicate, err := db.Company(context.Background(), guildID, userID, "found", "Moonlight Tea", requestID, key)
	if err != nil || duplicate || result.Name != "Moonlight Tea" || requester.request.Operation != "command-execute" ||
		requester.request.Command != "firma" || requester.request.CompanyAction != "found" || requester.request.CompanyName != "Moonlight Tea" ||
		requester.request.Namespace != "nekotori" || requester.request.GuildID != guildID || requester.request.UserID != userID ||
		requester.request.IdempotencyKey != key {
		t.Fatalf("company result=%+v request=%+v duplicate=%v err=%v", result, requester.request, duplicate, err)
	}
	requester.response.CommandResult.Duplicate = true
	if _, duplicate, err = db.Company(context.Background(), guildID, userID, "found", "Moonlight Tea", requestID, key); err != nil || !duplicate {
		t.Fatalf("company replay duplicate=%v err=%v", duplicate, err)
	}
	status := *requester.response.CommandResult.Company
	status.Action, status.FoundingCost = "status", 0
	requester.response.CommandResult.Duplicate = false
	requester.response.CommandResult.Company = &status
	if _, _, err = db.Company(context.Background(), guildID, userID, "status", "", requestID, ""); err != nil || requester.request.CompanyAction != "status" || requester.request.IdempotencyKey != "" {
		t.Fatalf("company status request=%+v err=%v", requester.request, err)
	}
	upgrade := status
	upgrade.Action, upgrade.Level, upgrade.DailyRevenue, upgrade.UpgradeCost, upgrade.NextUpgradeCost = "upgrade", 1, 30, 20, 30
	requester.response.CommandResult.Company = &upgrade
	if got, duplicate, callErr := db.Company(context.Background(), guildID, userID, "upgrade", "", requestID, key); callErr != nil || duplicate ||
		got.Level != 1 || got.DailyRevenue != 30 || got.UpgradeCost != 20 || requester.request.CompanyAction != "upgrade" {
		t.Fatalf("company upgrade=%+v request=%+v duplicate=%v err=%v", got, requester.request, duplicate, callErr)
	}
	renamed := status
	renamed.Action, renamed.Name = "rename", "Midnight Tea Room"
	requester.response.CommandResult.Company = &renamed
	if got, duplicate, callErr := db.Company(context.Background(), guildID, userID, "rename", renamed.Name, requestID, key); callErr != nil || duplicate ||
		got.Name != renamed.Name || requester.request.CompanyAction != "rename" || requester.request.CompanyName != renamed.Name {
		t.Fatalf("company rename=%+v request=%+v duplicate=%v err=%v", got, requester.request, duplicate, callErr)
	}
	bad := status
	bad.OwnerID = "423456789012345678"
	requester.response.CommandResult.Company = &bad
	if _, _, err = db.Company(context.Background(), guildID, userID, "status", "", requestID, ""); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("cross-owner company response error=%v", err)
	}
	for _, test := range []struct{ action, name, key string }{{"found", "", key}, {"rename", "", key}, {"collect", "unexpected", key}, {"status", "", key}, {"found", "Name", ""}, {"upgrade", "", ""}} {
		if _, _, err = db.Company(context.Background(), guildID, userID, test.action, test.name, requestID, test.key); !errors.Is(err, ErrInvalidResponse) {
			t.Errorf("invalid company request %+v error=%v", test, err)
		}
	}
}

func TestPropertyAdapterBindsGuildAndIdempotency(t *testing.T) {
	const guildID, userID, requestID, key = "223456789012345678", "323456789012345678", "property-1", "property-key"
	now := time.Now().UTC()
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: requestID, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "immobilie", Kind: "economy.property.v1", Property: &nekodbv1.PropertyResult{
			Action: "buy", GuildID: guildID, OwnerID: userID, PurchaseCost: 200, Balance: 800,
			PurchasedAt: now, NextCollectionAt: now, DefinitionVersion: 1}}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	result, duplicate, err := db.Property(context.Background(), guildID, userID, "buy", requestID, key)
	if err != nil || duplicate || result.PurchaseCost != 200 || requester.request.Operation != "command-execute" ||
		requester.request.Command != "immobilie" || requester.request.PropertyAction != "buy" || requester.request.Namespace != "nekotori" ||
		requester.request.GuildID != guildID || requester.request.UserID != userID || requester.request.IdempotencyKey != key {
		t.Fatalf("property result=%+v request=%+v duplicate=%v err=%v", result, requester.request, duplicate, err)
	}
	requester.response.CommandResult.Duplicate = true
	if _, duplicate, err = db.Property(context.Background(), guildID, userID, "buy", requestID, key); err != nil || !duplicate {
		t.Fatalf("property replay duplicate=%v err=%v", duplicate, err)
	}
	status := *requester.response.CommandResult.Property
	status.Action, status.PurchaseCost = "status", 0
	requester.response.CommandResult.Duplicate = false
	requester.response.CommandResult.Property = &status
	if _, _, err = db.Property(context.Background(), guildID, userID, "status", requestID, ""); err != nil || requester.request.PropertyAction != "status" || requester.request.IdempotencyKey != "" {
		t.Fatalf("property status request=%+v err=%v", requester.request, err)
	}
	bad := status
	bad.OwnerID = "423456789012345678"
	requester.response.CommandResult.Property = &bad
	if _, _, err = db.Property(context.Background(), guildID, userID, "status", requestID, ""); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("cross-owner property response error=%v", err)
	}
	for _, test := range []struct{ action, key string }{{"buy", ""}, {"collect", ""}, {"status", key}, {"invalid", ""}} {
		if _, _, err = db.Property(context.Background(), guildID, userID, test.action, requestID, test.key); !errors.Is(err, ErrInvalidResponse) {
			t.Errorf("invalid property action=%q key=%q error=%v", test.action, test.key, err)
		}
	}
}

func TestPropertyPortfolioAdapterValidatesAndRoutesTypedCatalog(t *testing.T) {
	const guildID, userID, requestID, key = "223456789012345678", "323456789012345678", "property-portfolio-1", "property-portfolio-key"
	portfolio := &nekodbv1.PropertyPortfolioResult{Action: "buy", GuildID: guildID, OwnerID: userID, PropertyID: "cottage",
		PurchaseCost: 200, Balance: 800, DefinitionVersion: 2, Assets: []nekodbv1.PropertyAssetState{{ID: "cottage", Name: "Moon Cottage",
			PurchaseCost: 200, DailyIncome: 25, Owned: true, PurchasedAt: time.Now().UTC(), NextCollectionAt: time.Now().UTC()}}}
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: requestID, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "immobilie", Kind: "economy.property.v1", PropertyPortfolio: portfolio}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	result, duplicate, err := db.PropertyPortfolio(context.Background(), guildID, userID, "buy", "cottage", requestID, key)
	if err != nil || duplicate || result.Balance != 800 || requester.request.Operation != "command-execute" ||
		requester.request.Command != "immobilie" || requester.request.PropertyAction != "buy" || requester.request.PropertyID != "cottage" ||
		requester.request.Namespace != "nekotori" || requester.request.GuildID != guildID || requester.request.UserID != userID ||
		requester.request.IdempotencyKey != key {
		t.Fatalf("portfolio result=%+v request=%+v duplicate=%v err=%v", result, requester.request, duplicate, err)
	}
	requester.response.CommandResult.Duplicate = true
	if _, duplicate, err = db.PropertyPortfolio(context.Background(), guildID, userID, "buy", "cottage", requestID, key); err != nil || !duplicate {
		t.Fatalf("portfolio replay duplicate=%v err=%v", duplicate, err)
	}
	status := &nekodbv1.PropertyPortfolioResult{Action: "status", GuildID: guildID, OwnerID: userID, DefinitionVersion: 2,
		Assets: []nekodbv1.PropertyAssetState{{ID: "cottage", Name: "Moon Cottage", PurchaseCost: 200, DailyIncome: 25, Owned: true,
			PurchasedAt: time.Now().UTC(), NextCollectionAt: time.Now().UTC()}}}
	requester.response.CommandResult.Duplicate = false
	requester.response.CommandResult.PropertyPortfolio = status
	if _, _, err = db.PropertyPortfolio(context.Background(), guildID, userID, "catalog", "", requestID, ""); err != nil || requester.request.PropertyAction != "catalog" {
		t.Fatalf("portfolio catalog request=%+v err=%v", requester.request, err)
	}
	bad := *status
	bad.OwnerID = "423456789012345678"
	requester.response.CommandResult.PropertyPortfolio = &bad
	if _, _, err = db.PropertyPortfolio(context.Background(), guildID, userID, "catalog", "", requestID, ""); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("cross-owner portfolio response error=%v", err)
	}
	for _, test := range []struct{ action, id, key string }{{"buy", "", key}, {"collect", "cottage", ""}, {"catalog", "", key}, {"invalid", "cottage", ""}} {
		if _, _, err = db.PropertyPortfolio(context.Background(), guildID, userID, test.action, test.id, requestID, test.key); !errors.Is(err, ErrInvalidResponse) {
			t.Errorf("invalid portfolio operation %+v err=%v", test, err)
		}
	}
}

func TestCompanyPortfolioAdapterValidatesScopedIdempotentOperations(t *testing.T) {
	const guildID, userID, requestID, key = "223456789012345678", "323456789012345678", "company-portfolio-1", "company-portfolio-key"
	now := time.Now().UTC()
	portfolio := &nekodbv1.CompanyPortfolioResult{Action: "found", GuildID: guildID, OwnerID: userID, CompanyID: "tea-house",
		CompanyName: "Moonlight Tea", FoundingCost: 200, Balance: 800, DefinitionVersion: 3,
		Assets: []nekodbv1.CompanyAssetState{{ID: "tea-house", Name: "Tea House", CompanyName: "Moonlight Tea",
			FoundingCost: 200, DailyRevenue: 25, Owned: true, FoundedAt: now, NextCollectionAt: now}}}
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: requestID, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "firma", Kind: "economy.company.v1", CompanyPortfolio: portfolio}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	result, duplicate, err := db.CompanyPortfolio(context.Background(), guildID, userID, "found", "tea-house", "Moonlight Tea", requestID, key)
	if err != nil || duplicate || result.Balance != 800 || requester.request.Operation != "command-execute" ||
		requester.request.Command != "firma" || requester.request.CompanyAction != "found" || requester.request.CompanyID != "tea-house" ||
		requester.request.CompanyName != "Moonlight Tea" || requester.request.Namespace != "nekotori" ||
		requester.request.GuildID != guildID || requester.request.UserID != userID || requester.request.IdempotencyKey != key {
		t.Fatalf("company portfolio result=%+v request=%+v duplicate=%v err=%v", result, requester.request, duplicate, err)
	}
	requester.response.CommandResult.Duplicate = true
	if _, duplicate, err = db.CompanyPortfolio(context.Background(), guildID, userID, "found", "tea-house", "Moonlight Tea", requestID, key); err != nil || !duplicate {
		t.Fatalf("duplicate replay=%v err=%v", duplicate, err)
	}
	requester.response.CommandResult.Duplicate = false
	requester.response.CommandResult.CompanyPortfolio = &nekodbv1.CompanyPortfolioResult{Action: "status", GuildID: guildID,
		OwnerID: userID, DefinitionVersion: 3, Assets: []nekodbv1.CompanyAssetState{
			{ID: "moon-bakery", Name: "Moon Bakery", FoundingCost: 300, DailyRevenue: 40},
			{ID: "tea-house", Name: "Tea House", FoundingCost: 200, DailyRevenue: 25, CompanyName: "Moonlight Tea",
				Owned: true, FoundedAt: now, NextCollectionAt: now},
		}}
	if _, _, err = db.CompanyPortfolio(context.Background(), guildID, userID, "catalog", "", "", requestID, ""); err != nil ||
		requester.request.CompanyAction != "catalog" || requester.request.CompanyID != "" {
		t.Fatalf("company portfolio catalog request=%+v err=%v", requester.request, err)
	}
	bad := *requester.response.CommandResult.CompanyPortfolio
	bad.GuildID = "423456789012345678"
	requester.response.CommandResult.CompanyPortfolio = &bad
	if _, _, err = db.CompanyPortfolio(context.Background(), guildID, userID, "catalog", "", "", requestID, ""); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("cross-guild company portfolio response error=%v", err)
	}
	for _, test := range []struct{ action, id, name, key string }{
		{"found", "", "Name", key}, {"collect", "tea-house", "", ""}, {"catalog", "tea-house", "", ""},
		{"rename", "tea-house", strings.Repeat("x", 49), key}, {"invalid", "tea-house", "", ""},
	} {
		if _, _, err = db.CompanyPortfolio(context.Background(), guildID, userID, test.action, test.id, test.name, requestID, test.key); !errors.Is(err, ErrInvalidResponse) {
			t.Errorf("invalid company portfolio operation %+v error=%v", test, err)
		}
	}
}

func TestMiningRigAdapterValidatesTypedDurableOperations(t *testing.T) {
	const guildID, userID, requestID, key = "223456789012345678", "323456789012345678", "rig-1", "rig-key"
	now := time.Now().UTC()
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: requestID, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "rig", Kind: "economy.mining-rig.v1", MiningRig: &nekodbv1.MiningRigResult{
			Action: "build", GuildID: guildID, OwnerID: userID, AssetID: "moonstone", WalletBalance: 800, Cost: 200,
			PurchasedAt: now, DefinitionVersion: 1}}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	result, duplicate, err := db.MiningRig(context.Background(), guildID, userID, "build", requestID, key)
	if err != nil || duplicate || result.AssetID != "moonstone" || result.WalletBalance != 800 || requester.request.Command != "rig" ||
		requester.request.MiningRigAction != "build" || requester.request.GuildID != guildID || requester.request.UserID != userID || requester.request.IdempotencyKey != key {
		t.Fatalf("mining rig result=%+v request=%+v duplicate=%v err=%v", result, requester.request, duplicate, err)
	}
	requester.response.CommandResult.Duplicate = true
	if _, duplicate, err = db.MiningRig(context.Background(), guildID, userID, "build", requestID, key); err != nil || !duplicate {
		t.Fatalf("duplicate replay=%v err=%v", duplicate, err)
	}
	status := *requester.response.CommandResult.MiningRig
	status.Action, status.Cost = "status", 0
	requester.response.CommandResult.Duplicate, requester.response.CommandResult.MiningRig = false, &status
	if _, _, err = db.MiningRig(context.Background(), guildID, userID, "status", requestID, ""); err != nil || requester.request.MiningRigAction != "status" || requester.request.IdempotencyKey != "" {
		t.Fatalf("status request=%+v err=%v", requester.request, err)
	}
	bad := status
	bad.AssetID = "../wallet"
	requester.response.CommandResult.MiningRig = &bad
	if _, _, err = db.MiningRig(context.Background(), guildID, userID, "status", requestID, ""); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("invalid asset response error=%v", err)
	}
	for _, test := range []struct{ action, idempotency string }{{"build", ""}, {"power", ""}, {"collect", ""}, {"status", key}, {"unknown", ""}} {
		if _, _, err := db.MiningRig(context.Background(), guildID, userID, test.action, requestID, test.idempotency); !errors.Is(err, ErrInvalidResponse) {
			t.Errorf("invalid rig action=%q idempotency=%q error=%v", test.action, test.idempotency, err)
		}
	}
}

func TestPrestigeAdapterBindsGuildIdentityAndIdempotency(t *testing.T) {
	const guildID, userID, requestID, key = "223456789012345678", "323456789012345678", "prestige-1", "prestige-key"
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: requestID, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "prestige", Kind: "economy.prestige.v1", Prestige: &nekodbv1.PrestigeResult{
			GuildID: guildID, UserID: userID, PreviousExperience: 900, PreviousLevel: 4, Prestige: 1,
			ClaimedAt: time.Now().UTC(), DefinitionVersion: 1}}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	result, duplicate, err := db.Prestige(context.Background(), guildID, userID, requestID, key)
	if err != nil || duplicate || result.Prestige != 1 || requester.request.Command != "prestige" ||
		requester.request.PrestigeAction != "claim" || requester.request.GuildID != guildID ||
		requester.request.UserID != userID || requester.request.IdempotencyKey != key {
		t.Fatalf("result=%+v request=%+v duplicate=%v err=%v", result, requester.request, duplicate, err)
	}
	requester.response.CommandResult.Duplicate = true
	if _, duplicate, err = db.Prestige(context.Background(), guildID, userID, requestID, key); err != nil || !duplicate {
		t.Fatalf("duplicate replay=%v err=%v", duplicate, err)
	}
	invalid := *requester.response.CommandResult.Prestige
	invalid.UserID = "423456789012345678"
	requester.response.CommandResult.Prestige = &invalid
	if _, _, err = db.Prestige(context.Background(), guildID, userID, requestID, key); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("mismatched identity error=%v", err)
	}
	if _, _, err = db.Prestige(context.Background(), guildID, userID, requestID, ""); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("missing idempotency key error=%v", err)
	}
}

func TestAchievementAdapterBindsGuildClaimAndValidatesTypedResults(t *testing.T) {
	const guildID, userID, requestID, achievementID = "223456789012345678", "323456789012345678", "423456789012345678", "first-steps"
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: requestID, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "achievements", Kind: "economy.achievements.v1", Achievements: &nekodbv1.AchievementsResult{
			Action: "claim", GuildID: guildID, UserID: userID, AchievementID: achievementID, RewardNekoCoins: 40,
			Balance: 140, ClaimedAt: time.Now().UTC(), DefinitionVersion: 2}}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	result, duplicate, err := db.Achievement(context.Background(), guildID, userID, "claim", achievementID, requestID, requestID)
	if err != nil || duplicate || result.Balance != 140 || requester.request.AchievementAction != "claim" ||
		requester.request.AchievementID != achievementID || requester.request.GuildID != guildID || requester.request.UserID != userID ||
		requester.request.IdempotencyKey != requestID {
		t.Fatalf("achievement claim=%+v request=%+v duplicate=%v err=%v", result, requester.request, duplicate, err)
	}
	requester.response.CommandResult.Duplicate = true
	if _, duplicate, err = db.Achievement(context.Background(), guildID, userID, "claim", achievementID, requestID, requestID); err != nil || !duplicate {
		t.Fatalf("idempotent achievement replay=%v err=%v", duplicate, err)
	}
	list := nekodbv1.AchievementsResult{Action: "list", GuildID: guildID, UserID: userID, Balance: 140, DefinitionVersion: 2,
		Items: []nekodbv1.AchievementItem{{ID: achievementID, Name: "First Steps", RewardNekoCoins: 40, Unlocked: true, Claimed: true}}}
	requester.response.CommandResult.Duplicate = false
	requester.response.CommandResult.Achievements = &list
	listed, duplicate, err := db.Achievement(context.Background(), guildID, userID, "list", "", requestID, "")
	if err != nil || duplicate || len(listed.Items) != 1 || !listed.Items[0].Claimed {
		t.Fatalf("achievement list=%+v duplicate=%v err=%v", listed, duplicate, err)
	}
	list.Items[0].ID = "unsafe id"
	requester.response.CommandResult.Achievements = &list
	if _, _, err := db.Achievement(context.Background(), guildID, userID, "list", "", requestID, ""); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("malformed achievement response error=%v", err)
	}
}

func TestFullProfileAdapterReturnsValidatedNekoDBSnapshot(t *testing.T) {
	const guildID, userID = "223456789012345678", "323456789012345678"
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "profile", Profile: &nekodbv1.ProfileResult{
			GuildID: guildID, UserID: userID, Balance: 850, BankBalance: 120, DailyStreak: 4,
			Experience: 0, Level: 1, Prestige: 2}}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.FullProfile(context.Background(), guildID, userID)
	if err != nil || got.Prestige != 2 || got.Experience != 0 || got.Balance != 850 ||
		requester.request.Command != "profile" || requester.request.GuildID != guildID || requester.request.UserID != userID {
		t.Fatalf("profile=%+v request=%+v err=%v", got, requester.request, err)
	}
	bad := *requester.response.CommandResult.Profile
	bad.UserID = "423456789012345678"
	requester.response.CommandResult.Profile = &bad
	if _, err := db.FullProfile(context.Background(), guildID, userID); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("cross-user profile response error=%v", err)
	}
}

func TestLoanAdapterBindsGuildIdentityAndDurableIdempotency(t *testing.T) {
	const guildID, userID, interactionID = "223456789012345678", "323456789012345678", "423456789012345678"
	loan := &nekodbv1.LoanResult{Action: "borrow", GuildID: guildID, UserID: userID, Amount: 500, Fee: 25,
		DebtBalance: 525, WalletBalance: 500, TransactedAt: time.Now().UTC(), DefinitionVersion: 3}
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: "transport-1", OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "loan", Kind: "economy.loan.v1", Loan: loan}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	got, duplicate, err := db.Loan(context.Background(), guildID, userID, "borrow", 500,
		"loan-"+interactionID, "loan-"+interactionID)
	if err != nil || duplicate || got.DebtBalance != 525 || requester.request.Operation != "command-execute" ||
		requester.request.Command != "loan" || requester.request.Namespace != "nekotori" ||
		requester.request.GuildID != guildID || requester.request.UserID != userID ||
		requester.request.LoanAction != "borrow" || requester.request.Amount != 500 ||
		requester.request.RequestID != "loan-"+interactionID || requester.request.IdempotencyKey != "loan-"+interactionID {
		t.Fatalf("loan adapter result=%+v duplicate=%v request=%+v err=%v", got, duplicate, requester.request, err)
	}
	requester.response.CommandResult.Duplicate = true
	got, duplicate, err = db.Loan(context.Background(), guildID, userID, "borrow", 500,
		"loan-"+interactionID, "loan-"+interactionID)
	if err != nil || !duplicate || got.Amount != 500 {
		t.Fatalf("loan replay=%+v duplicate=%v err=%v", got, duplicate, err)
	}
	requester.response.CommandResult.Loan.UserID = "423456789012345678"
	if _, _, err := db.Loan(context.Background(), guildID, userID, "borrow", 500,
		"loan-"+interactionID, "loan-"+interactionID); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("cross-user loan result err=%v, want invalid response", err)
	}
}

func TestBountyAdapterBindsGuildIdentityAndIdempotency(t *testing.T) {
	const guildID, userID, requestID = "223456789012345678", "323456789012345678", "423456789012345678"
	bounty := &nekodbv1.BountyResult{Action: "create", GuildID: guildID, BountyID: "0123456789abcdef", CreatorID: userID,
		Description: "Find the silver bell.", State: "open", Reward: 250, UpdatedAt: time.Now().UTC()}
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: "bounty-" + requestID, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "bounty", Kind: "economy.bounty.v1", Bounty: bounty}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	got, duplicate, err := db.Bounty(context.Background(), guildID, userID, "create", "", bounty.Description, 250,
		"bounty-"+requestID, "bounty-"+requestID)
	if err != nil || duplicate || got.BountyID != bounty.BountyID || requester.request.Operation != "command-execute" ||
		requester.request.Command != "bounty" || requester.request.Namespace != "nekotori" || requester.request.GuildID != guildID ||
		requester.request.UserID != userID || requester.request.BountyAction != "create" || requester.request.Amount != 250 ||
		requester.request.BountyDescription != bounty.Description || requester.request.IdempotencyKey != "bounty-"+requestID {
		t.Fatalf("bounty result=%+v duplicate=%v request=%+v err=%v", got, duplicate, requester.request, err)
	}
	requester.response.CommandResult.Duplicate = true
	got, duplicate, err = db.Bounty(context.Background(), guildID, userID, "create", "", bounty.Description, 250,
		"bounty-"+requestID, "bounty-"+requestID)
	if err != nil || !duplicate || got.BountyID != bounty.BountyID {
		t.Fatalf("bounty replay=%+v duplicate=%v err=%v", got, duplicate, err)
	}
	requester.response.CommandResult.Bounty.GuildID = "523456789012345678"
	if _, _, err := db.Bounty(context.Background(), guildID, userID, "create", "", bounty.Description, 250,
		"bounty-"+requestID, "bounty-"+requestID); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("cross-guild bounty result error=%v", err)
	}
}

func TestGiveawayAdapterBindsGuildIdentityAndIdempotency(t *testing.T) {
	guildID, userID, requestID := "123456789012345678", "223456789012345678", "323456789012345678"
	giveaway := &nekodbv1.GiveawayResult{Action: "create", GuildID: guildID, GiveawayID: "0123456789abcdef",
		CreatorID: userID, Title: "A community prize", State: "open", Reward: 250, UpdatedAt: time.Now().UTC(), DefinitionVersion: 1}
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: "giveaway-" + requestID, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "giveaway", Kind: "economy.giveaway.v1", Giveaway: giveaway}}}
	db := &Database{client: requester, namespace: "nekotori"}
	got, duplicate, err := db.Giveaway(context.Background(), guildID, userID, "create", "", giveaway.Title, 250,
		"giveaway-"+requestID, "giveaway-"+requestID)
	if err != nil || duplicate || got.GiveawayID != giveaway.GiveawayID || requester.request.Operation != "command-execute" ||
		requester.request.Command != "giveaway" || requester.request.Namespace != "nekotori" || requester.request.GuildID != guildID ||
		requester.request.UserID != userID || requester.request.GiveawayAction != "create" || requester.request.Amount != 250 ||
		requester.request.GiveawayTitle != giveaway.Title || requester.request.IdempotencyKey != "giveaway-"+requestID {
		t.Fatalf("giveaway=%+v duplicate=%v request=%+v err=%v", got, duplicate, requester.request, err)
	}
	requester.response.CommandResult.Duplicate = true
	got, duplicate, err = db.Giveaway(context.Background(), guildID, userID, "create", "", giveaway.Title, 250,
		"giveaway-"+requestID, "giveaway-"+requestID)
	if err != nil || !duplicate || got.GiveawayID != giveaway.GiveawayID {
		t.Fatalf("giveaway replay=%+v duplicate=%v err=%v", got, duplicate, err)
	}
	requester.response.CommandResult.Giveaway.GuildID = "523456789012345678"
	if _, _, err := db.Giveaway(context.Background(), guildID, userID, "create", "", giveaway.Title, 250,
		"giveaway-"+requestID, "giveaway-"+requestID); !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("cross-guild giveaway result error=%v", err)
	}
}

func TestCryptoAdapterUsesReadOnlyReadsAndValidatesTrades(t *testing.T) {
	const guildID, userID, requestID = "223456789012345678", "323456789012345678", "crypto-request"
	base := nekodbv1.CryptoMarketResult{GuildID: guildID, UserID: userID, TransactedAt: time.Now().UTC(), DefinitionVersion: 2}
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: requestID, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "crypto", Kind: "economy.crypto.v1", CryptoMarket: &base}}}
	db := &Database{client: requester, namespace: "nekotori"}
	base.Action = "market"
	base.Quotes = []nekodbv1.CryptoQuote{{AssetID: "moonstone", Name: "Moonstone", PriceNekoCoins: 20}}
	requester.response.CommandResult.CryptoMarket = &base
	if _, err := db.CryptoMarket(context.Background(), guildID, userID, "market", "", 0, requestID, ""); err != nil ||
		requester.request.Command != "crypto" || requester.request.CryptoAction != "market" || requester.request.IdempotencyKey != "" {
		t.Fatalf("market read request=%+v err=%v", requester.request, err)
	}
	base.Action, base.AssetID, base.Units, base.UnitPrice, base.Total, base.NekoCoinBalance, base.Holding = "buy", "moonstone", 2, 20, 40, 60, 2
	requester.response.CommandResult.CryptoMarket = &base
	result, err := db.CryptoMarket(context.Background(), guildID, userID, "buy", "moonstone", 2, requestID, "crypto-request-key")
	if err != nil || result.CryptoMarket == nil || result.CryptoMarket.Total != 40 ||
		requester.request.IdempotencyKey != "crypto-request-key" || requester.request.Quantity != 2 {
		t.Fatalf("buy result=%+v request=%+v err=%v", result.CryptoMarket, requester.request, err)
	}
	for name, mutate := range map[string]func(*nekodbv1.CryptoMarketResult){
		"wrong guild":      func(value *nekodbv1.CryptoMarketResult) { value.GuildID = "423456789012345678" },
		"mismatched total": func(value *nekodbv1.CryptoMarketResult) { value.Total++ },
		"unsorted quotes": func(value *nekodbv1.CryptoMarketResult) {
			value.Quotes = append(value.Quotes, nekodbv1.CryptoQuote{AssetID: "amber", Name: "Amber", PriceNekoCoins: 3})
		},
	} {
		malformed := base
		malformed.Quotes = append([]nekodbv1.CryptoQuote(nil), base.Quotes...)
		mutate(&malformed)
		requester.response.CommandResult.CryptoMarket = &malformed
		if _, err := db.CryptoMarket(context.Background(), guildID, userID, "buy", "moonstone", 2, requestID, "crypto-request-key"); !errors.Is(err, ErrInvalidResponse) {
			t.Errorf("%s: expected malformed response error, got %v", name, err)
		}
	}
}

func TestStockMarketAdapterBindsScopeAndRejectsMalformedResults(t *testing.T) {
	const guildID, userID = "223456789012345678", "323456789012345678"
	quote := nekodbv1.StockQuote{AssetID: "moon", Name: "Moonlight Co.", Price: 100,
		AsOf: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC), GuildID: guildID}
	market := &nekodbv1.StockMarketResult{Action: "buy", GuildID: guildID, UserID: userID, AssetID: "moon", Shares: 2,
		UnitPrice: 100, Total: 200, Balance: 800, Position: 2, Quotes: []nekodbv1.StockQuote{quote},
		TransactedAt: time.Now().UTC(), DefinitionVersion: 3}
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: "stock-request", OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "stocks", Kind: "economy.stockmarket.v1", StockMarket: market}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	result, err := db.StockMarket(context.Background(), guildID, userID, "buy", "moon", 2, "stock-request", "stock-key")
	if err != nil || result.StockMarket != market {
		t.Fatalf("stock result=%+v err=%v", result.StockMarket, err)
	}
	request := requester.request
	if request.Operation != "command-execute" || request.Command != "stocks" || request.Namespace != "nekotori" ||
		request.GuildID != guildID || request.UserID != userID || request.StockAction != "buy" || request.ItemID != "moon" ||
		request.Quantity != 2 || request.RequestID != "stock-request" || request.IdempotencyKey != "stock-key" {
		t.Fatalf("stock request scope/idempotency=%+v", request)
	}
	for name, malformed := range map[string]nekodbv1.StockMarketResult{
		"wrong guild": func() nekodbv1.StockMarketResult {
			value := *market
			value.GuildID = "423456789012345678"
			return value
		}(),
		"wrong action": func() nekodbv1.StockMarketResult { value := *market; value.Action = "sell"; return value }(),
		"unsorted quotes": func() nekodbv1.StockMarketResult {
			value := *market
			value.Quotes = []nekodbv1.StockQuote{quote, quote}
			return value
		}(),
		"missing result": {},
	} {
		t.Run(name, func(t *testing.T) {
			badRequester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: "stock-request", OK: true,
				CommandResult: &nekodbv1.CommandResult{Name: "stocks", Kind: "economy.stockmarket.v1", StockMarket: &malformed}}}
			badDB, err := newWithRequester("nekotori", badRequester)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := badDB.StockMarket(context.Background(), guildID, userID, "buy", "moon", 2, "stock-request", "stock-key"); !errors.Is(err, ErrInvalidResponse) {
				t.Fatalf("malformed stock result error=%v", err)
			}
		})
	}
}

func TestStockMarketDividendAdapterRequiresDurablePayoutEvidence(t *testing.T) {
	const guildID, userID, requestID = "223456789012345678", "323456789012345678", "423456789012345678"
	result := &nekodbv1.StockMarketResult{Action: "dividend", GuildID: guildID, UserID: userID, Dividend: 15,
		DividendDay: "2026-12-02", Balance: 115, TransactedAt: time.Now().UTC(), DefinitionVersion: 1}
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: requestID, OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "stocks", Kind: "economy.stockmarket.v1", StockMarket: result}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.StockMarket(context.Background(), guildID, userID, "dividend", "", 0, requestID, "stocks-"+requestID)
	if err != nil || got.StockMarket == nil || got.StockMarket.Dividend != 15 || requester.request.StockAction != "dividend" ||
		requester.request.IdempotencyKey != "stocks-"+requestID {
		t.Fatalf("dividend adapter result=%+v request=%+v err=%v", got.StockMarket, requester.request, err)
	}
	for name, malformed := range map[string]nekodbv1.StockMarketResult{
		"zero payout": func() nekodbv1.StockMarketResult { value := *result; value.Dividend = 0; return value }(),
		"bad day":     func() nekodbv1.StockMarketResult { value := *result; value.DividendDay = "yesterday"; return value }(),
	} {
		t.Run(name, func(t *testing.T) {
			badRequester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: requestID, OK: true,
				CommandResult: &nekodbv1.CommandResult{Name: "stocks", Kind: "economy.stockmarket.v1", StockMarket: &malformed}}}
			badDB, err := newWithRequester("nekotori", badRequester)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := badDB.StockMarket(context.Background(), guildID, userID, "dividend", "", 0, requestID, "stocks-"+requestID); !errors.Is(err, ErrInvalidResponse) {
				t.Fatalf("malformed dividend error=%v", err)
			}
		})
	}
}

func TestSlotsAdapterBindsGuildWagerAndValidatesDurableResult(t *testing.T) {
	const guildID, userID = "223456789012345678", "323456789012345678"
	spin := nekodbv1.SlotsResult{GuildID: guildID, UserID: userID, Bet: 25, Payout: 50, Net: 25, Balance: 75,
		Symbols: [3]string{"moon", "moon", "moon"}, PlayedAt: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC), DefinitionVersion: 4}
	commandResult := &nekodbv1.CommandResult{Name: "slots", DefinitionVersion: 4, Kind: "economy.slots.v1", Duplicate: true, Slots: &spin}
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: "slots-interaction", OK: true,
		CommandResult: commandResult}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	got, duplicate, err := db.Slots(context.Background(), guildID, userID, 25, "stable-slots-key")
	if err != nil || !duplicate || got != spin {
		t.Fatalf("spin=%+v duplicate=%v err=%v", got, duplicate, err)
	}
	if request := requester.request; request.Operation != "command-execute" || request.Command != "slots" ||
		request.Namespace != "nekotori" || request.GuildID != guildID || request.UserID != userID || request.Amount != 25 ||
		request.IdempotencyKey != "stable-slots-key" {
		t.Fatalf("slots request scope=%+v", request)
	}
	for name, malformed := range map[string]nekodbv1.SlotsResult{
		"wrong guild": {GuildID: "423456789012345678", UserID: userID, Bet: 25, Payout: 50, Net: 25, Balance: 75,
			Symbols: spin.Symbols, PlayedAt: spin.PlayedAt, DefinitionVersion: 1},
		"bad accounting": {GuildID: guildID, UserID: userID, Bet: 25, Payout: 0, Net: 1, Balance: 75,
			Symbols: spin.Symbols, PlayedAt: spin.PlayedAt, DefinitionVersion: 1},
		"missing symbols": {GuildID: guildID, UserID: userID, Bet: 25, Payout: 0, Net: -25, Balance: 50,
			PlayedAt: spin.PlayedAt, DefinitionVersion: 1},
	} {
		t.Run(name, func(t *testing.T) {
			bad := *commandResult
			bad.Slots = &malformed
			badRequester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: "slots-interaction", OK: true,
				CommandResult: &bad}}
			badDB, err := newWithRequester("nekotori", badRequester)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := badDB.Slots(context.Background(), guildID, userID, 25, "stable-slots-key"); !errors.Is(err, ErrInvalidResponse) {
				t.Fatalf("malformed slot result error=%v", err)
			}
		})
	}
}

func TestCoinflipAdapterBindsChoiceAndValidatesAccounting(t *testing.T) {
	const guildID, userID = "223456789012345678", "323456789012345678"
	flip := nekodbv1.CoinflipResult{GuildID: guildID, UserID: userID, Choice: "tails", Outcome: "tails", Won: true,
		Bet: 25, Payout: 50, Net: 25, Balance: 75, PlayedAt: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC), DefinitionVersion: 4}
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: "coinflip-request", OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "coinflip", DefinitionVersion: 4, Kind: "economy.coinflip.v1", Duplicate: true,
			Coinflip: &flip}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	got, duplicate, err := db.Coinflip(context.Background(), guildID, userID, "tails", 25, "stable-coinflip-key")
	if err != nil || !duplicate || got != flip {
		t.Fatalf("flip=%+v duplicate=%v err=%v", got, duplicate, err)
	}
	if request := requester.request; request.Operation != "command-execute" || request.Command != "coinflip" ||
		request.Namespace != "nekotori" || request.GuildID != guildID || request.UserID != userID || request.ItemID != "tails" ||
		request.Amount != 25 || request.IdempotencyKey != "stable-coinflip-key" {
		t.Fatalf("coinflip request scope=%+v", request)
	}
	for name, malformed := range map[string]nekodbv1.CoinflipResult{
		"wrong user": {GuildID: guildID, UserID: "423456789012345678", Choice: "tails", Outcome: "tails", Won: true,
			Bet: 25, Payout: 50, Net: 25, Balance: 75, PlayedAt: flip.PlayedAt, DefinitionVersion: 4},
		"wrong outcome": {GuildID: guildID, UserID: userID, Choice: "tails", Outcome: "heads", Won: true,
			Bet: 25, Payout: 50, Net: 25, Balance: 75, PlayedAt: flip.PlayedAt, DefinitionVersion: 4},
		"bad accounting": {GuildID: guildID, UserID: userID, Choice: "tails", Outcome: "tails", Won: true,
			Bet: 25, Payout: 0, Net: -25, Balance: 75, PlayedAt: flip.PlayedAt, DefinitionVersion: 4},
	} {
		t.Run(name, func(t *testing.T) {
			bad := *requester.response.CommandResult
			bad.Coinflip = &malformed
			badRequester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: "coinflip-request", OK: true,
				CommandResult: &bad}}
			badDB, err := newWithRequester("nekotori", badRequester)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := badDB.Coinflip(context.Background(), guildID, userID, "tails", 25, "stable-coinflip-key"); !errors.Is(err, ErrInvalidResponse) {
				t.Fatalf("malformed coinflip result error=%v", err)
			}
		})
	}
}

func TestRockPaperScissorsAdapterBindsChoiceAndValidatesAccounting(t *testing.T) {
	const guildID, userID = "223456789012345678", "323456789012345678"
	played := nekodbv1.RockPaperScissorsResult{GuildID: guildID, UserID: userID, Choice: "rock", Outcome: "scissors", Won: true,
		Bet: 25, Payout: 50, Net: 25, Balance: 75, PlayedAt: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC), DefinitionVersion: 4}
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: "rps-request", OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "rockpaperscissors", DefinitionVersion: 4,
			Kind: "economy.rockpaperscissors.v1", Duplicate: true, RockPaperScissors: &played}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	got, duplicate, err := db.RockPaperScissors(context.Background(), guildID, userID, "rock", 25, "stable-rps-key")
	if err != nil || !duplicate || got != played {
		t.Fatalf("RPS=%+v duplicate=%v err=%v", got, duplicate, err)
	}
	if request := requester.request; request.Operation != "command-execute" || request.Command != "rockpaperscissors" ||
		request.Namespace != "nekotori" || request.GuildID != guildID || request.UserID != userID || request.ItemID != "rock" ||
		request.Amount != 25 || request.IdempotencyKey != "stable-rps-key" {
		t.Fatalf("RPS request scope=%+v", request)
	}
	for name, malformed := range map[string]nekodbv1.RockPaperScissorsResult{
		"wrong user": {GuildID: guildID, UserID: "423456789012345678", Choice: "rock", Outcome: "scissors", Won: true,
			Bet: 25, Payout: 50, Net: 25, Balance: 75, PlayedAt: played.PlayedAt, DefinitionVersion: 4},
		"invalid tie payout": {GuildID: guildID, UserID: userID, Choice: "rock", Outcome: "rock", Tie: true,
			Bet: 25, Payout: 0, Net: -25, Balance: 50, PlayedAt: played.PlayedAt, DefinitionVersion: 4},
		"wrong win accounting": {GuildID: guildID, UserID: userID, Choice: "rock", Outcome: "scissors", Won: true,
			Bet: 25, Payout: 25, Net: 0, Balance: 75, PlayedAt: played.PlayedAt, DefinitionVersion: 4},
	} {
		t.Run(name, func(t *testing.T) {
			bad := *requester.response.CommandResult
			bad.RockPaperScissors = &malformed
			badRequester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: "rps-request", OK: true,
				CommandResult: &bad}}
			badDB, err := newWithRequester("nekotori", badRequester)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := badDB.RockPaperScissors(context.Background(), guildID, userID, "rock", 25, "stable-rps-key"); !errors.Is(err, ErrInvalidResponse) {
				t.Fatalf("malformed RPS result error=%v", err)
			}
		})
	}
}

func TestOpenCratesAdapterBindsQuantityAndValidatesDurableResult(t *testing.T) {
	const guildID, userID = "123456789012345678", "223456789012345678"
	opened := nekodbv1.CrateOpenResult{GuildID: guildID, UserID: userID, CrateID: "mystery-crate", CrateName: "Mystery Crate",
		Opened: 2, Rewards: []nekodbv1.CrateReward{{ID: "moon-gem", Name: "Moon Gem", Count: 4}},
		OpenedAt: time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC), DefinitionVersion: 4}
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: "open-request", OK: true,
		CommandResult: &nekodbv1.CommandResult{Name: "opencrates", Kind: "economy.opencrates.v1", Duplicate: true,
			DefinitionVersion: 4, CrateOpen: &opened}}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	got, duplicate, err := db.OpenCrates(context.Background(), guildID, userID, 2, "stable-open-key")
	if err != nil || !duplicate || got.CrateID != "mystery-crate" || got.Rewards[0].Count != 4 {
		t.Fatalf("open result=%+v duplicate=%v err=%v", got, duplicate, err)
	}
	if request := requester.request; request.Operation != "command-execute" || request.Command != "opencrates" ||
		request.GuildID != guildID || request.UserID != userID || request.Quantity != 2 || request.IdempotencyKey != "stable-open-key" {
		t.Fatalf("open request=%+v", request)
	}
	for name, malformed := range map[string]nekodbv1.CrateOpenResult{
		"wrong user":     func() nekodbv1.CrateOpenResult { value := opened; value.UserID = "323456789012345678"; return value }(),
		"missing reward": func() nekodbv1.CrateOpenResult { value := opened; value.Rewards = nil; return value }(),
		"invalid reward": func() nekodbv1.CrateOpenResult {
			value := opened
			value.Rewards = []nekodbv1.CrateReward{{ID: "bad id", Name: "Moon Gem", Count: 1}}
			return value
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			badResult := *requester.response.CommandResult
			badResult.CrateOpen = &malformed
			badRequester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: "open-request", OK: true,
				CommandResult: &badResult}}
			badDB, err := newWithRequester("nekotori", badRequester)
			if err != nil {
				t.Fatal(err)
			}
			if _, _, err := badDB.OpenCrates(context.Background(), guildID, userID, 2, "stable-open-key"); !errors.Is(err, ErrInvalidResponse) {
				t.Fatalf("malformed response error=%v", err)
			}
		})
	}
}

func TestLedgerEntryIDsAcceptOnlyMarketplacePartySuffixes(t *testing.T) {
	base := strings.Repeat("a", 64)
	for _, value := range []string{base, base + ":buyer", base + ":seller"} {
		if !validLedgerEntryID(value) {
			t.Errorf("valid ledger entry ID %q was rejected", value)
		}
	}
	for _, value := range []string{base + ":other", base + ":buyer:extra", strings.Repeat("a", 63) + ":buyer", strings.ToUpper(base) + ":seller"} {
		if validLedgerEntryID(value) {
			t.Errorf("invalid ledger entry ID %q was accepted", value)
		}
	}
}

func TestValidHistoryKindMatchesNekoDBLedgerContract(t *testing.T) {
	for _, kind := range []string{
		"daily", "reward", "career", "purchase", "refund", "transfer", "robbery", "bank", "slots", "adjustment",
		"stock-buy", "stock-sell", "stock-dividend", "crypto-buy", "crypto-sell", "market-list", "market-cancel",
		"market-buy", "market-sale", "loan-borrow", "loan-repay", "work-upgrade", "bounty-escrow", "bounty-award",
		"bounty-release", "giveaway-escrow", "giveaway-award", "giveaway-release", "company-found", "company-revenue",
		"company-upgrade", "property-purchase", "property-income", "mining-rig-buy", "mining-electricity", "achievement-reward",
	} {
		if !validHistoryKind(kind) {
			t.Errorf("NekoDB ledger kind %q was rejected", kind)
		}
	}
	for _, kind := range []string{"", "unknown", "admin-secret", "company-delete"} {
		if validHistoryKind(kind) {
			t.Errorf("unsupported ledger kind %q was accepted", kind)
		}
	}
}

func TestCompanyLedgerReferenceAcceptsPortfolioIDsAndLegacyDigests(t *testing.T) {
	if !validLedgerReference("company-found", "tea-house") || !validLedgerReference("company-revenue", strings.Repeat("a", 64)) {
		t.Fatal("valid portfolio ID or legacy digest was rejected for company history")
	}
	for _, value := range []string{"../wallet", "Tea-House", "tea-house:extra"} {
		if validLedgerReference("company-found", value) {
			t.Errorf("invalid company reference %q was accepted", value)
		}
	}
	if validLedgerReference("daily", "tea-house") {
		t.Fatal("company ID was accepted for a non-company ledger kind")
	}
}

func TestHistoryPageAcceptsCurrentNekoDBLedgerKinds(t *testing.T) {
	const guildID, userID, counterpartyID = "223456789012345678", "323456789012345678", "423456789012345678"
	kinds := []string{
		"daily", "reward", "career", "purchase", "refund", "transfer", "robbery", "bank", "slots", "adjustment",
		"stock-buy", "stock-sell", "stock-dividend", "crypto-buy", "crypto-sell", "market-list", "market-cancel",
		"market-buy", "market-sale", "loan-borrow", "loan-repay", "work-upgrade", "bounty-escrow", "bounty-award",
		"bounty-release", "giveaway-escrow", "giveaway-award", "giveaway-release", "company-found", "company-revenue",
		"company-upgrade", "property-purchase", "property-income", "mining-rig-buy", "mining-electricity", "achievement-reward",
	}
	entry := func(kind string) nekodbv1.EconomyLedgerEntry {
		counterparty := ""
		reference := strings.Repeat("b", 64)
		if kind == "transfer" || kind == "robbery" {
			counterparty = counterpartyID
		}
		if kind == "company-found" || kind == "company-revenue" || kind == "company-upgrade" {
			reference = "tea-house"
		}
		return nekodbv1.EconomyLedgerEntry{Sequence: 1, ID: strings.Repeat("a", 64), GuildID: guildID, UserID: userID,
			Kind: kind, WalletDelta: 1, WalletBalance: 1, CounterpartyID: counterparty,
			Reference: reference, OccurredAt: time.Unix(1_700_000_000, 0).UTC()}
	}
	requester := &responseRequester{}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			requester.response = nekodbv1.Response{Version: nekodbv1.Version, OK: true,
				EconomyHistory: &nekodbv1.EconomyHistoryPage{Entries: []nekodbv1.EconomyLedgerEntry{entry(kind)}}}
			page, err := db.HistoryPage(context.Background(), guildID, userID, "", 1)
			if err != nil || len(page.Entries) != 1 || page.Entries[0].Kind != kind {
				t.Fatalf("history response for %q: page=%+v err=%v", kind, page, err)
			}
		})
	}
}

func TestServerCapabilitiesValidatesEffectiveOperationList(t *testing.T) {
	payload, err := json.Marshal(ServerCapabilities{ProtocolVersion: nekodbv1.Version,
		Operations: []string{"capabilities", "command-execute", "health"}})
	if err != nil {
		t.Fatal(err)
	}
	requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version, RequestID: "test", OK: true, Value: payload}}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	missing, err := db.VerifyRequiredOperations(context.Background())
	if err != nil || len(missing) != len(RequiredOperations())-3 {
		t.Fatalf("missing operations=%v err=%v", missing, err)
	}
	if requester.request.Operation != "capabilities" || requester.request.Namespace != "" {
		t.Fatalf("capabilities request disclosed scope or used wrong operation: %+v", requester.request)
	}
	if len(RequiredOperations()) == 0 || RequiredOperations()[0] != "capabilities" {
		t.Fatal("required operations are unexpectedly empty or missing capabilities")
	}
}

func TestVerifyRequiredOperationsAcceptsCompleteGrantSet(t *testing.T) {
	operations := RequiredOperations()
	payload, err := json.Marshal(ServerCapabilities{ProtocolVersion: nekodbv1.Version, Operations: operations})
	if err != nil {
		t.Fatal(err)
	}
	db, err := newWithRequester("nekotori", &responseRequester{response: nekodbv1.Response{
		Version: nekodbv1.Version, RequestID: "test", OK: true, Value: payload,
	}})
	if err != nil {
		t.Fatal(err)
	}
	missing, err := db.VerifyRequiredOperations(context.Background())
	if err != nil || len(missing) != 0 {
		t.Fatalf("complete operation grant set missing=%v err=%v", missing, err)
	}
}

func TestServerCapabilitiesRejectsMalformedPayloads(t *testing.T) {
	cases := map[string][]byte{
		"wrong version":        []byte(`{"protocol_version":2,"operations":["health"]}`),
		"unsorted operations":  []byte(`{"protocol_version":1,"operations":["health","capabilities"]}`),
		"duplicate operations": []byte(`{"protocol_version":1,"operations":["health","health"]}`),
		"invalid operation":    []byte(`{"protocol_version":1,"operations":["not an operation"]}`),
		"unknown field":        []byte(`{"protocol_version":1,"operations":["health"],"namespace":"secret"}`),
		"trailing JSON":        []byte(`{"protocol_version":1,"operations":["health"]}{}`),
		"empty result":         nil,
		"oversized result":     bytes.Repeat([]byte("x"), maxCapabilitiesPayloadBytes+1),
	}
	for name, payload := range cases {
		t.Run(name, func(t *testing.T) {
			requester := &responseRequester{response: nekodbv1.Response{Version: nekodbv1.Version,
				RequestID: "test", OK: true, Value: payload}}
			db, err := newWithRequester("nekotori", requester)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.ServerCapabilities(context.Background()); !errors.Is(err, ErrInvalidResponse) {
				t.Fatalf("malformed capability response error=%v", err)
			}
		})
	}
}

func (s *closeTrackingRequester) Close() error {
	s.closed = true
	return nil
}

func (*tlsReloadTrackingRequester) Do(context.Context, nekodbv1.Request) (nekodbv1.Response, error) {
	return nekodbv1.Response{}, nil
}

func (s *tlsReloadTrackingRequester) ReloadTLS(caFile, certFile, keyFile string) error {
	s.caFile, s.certFile, s.keyFile = caFile, certFile, keyFile
	return s.reloadErr
}

func TestDatabaseCloseReleasesOptionalRequester(t *testing.T) {
	requester := &closeTrackingRequester{}
	db, err := newWithRequester("nekotori", requester)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil || !requester.closed {
		t.Fatalf("close delegated=%v err=%v", requester.closed, err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("second close: %v", err)
	}
}

func TestDatabaseTLSReloadUsesConfiguredFilesAndPreservesErrors(t *testing.T) {
	requester := &tlsReloadTrackingRequester{}
	db := &Database{client: requester, namespace: "nekotori", caFile: "C:\\test\\server-ca.pem",
		clientCertFile: "C:\\test\\client.pem", clientKeyFile: "C:\\test\\client-key.pem"}
	if err := db.ReloadTLS(); err != nil {
		t.Fatalf("reload configured TLS files: %v", err)
	}
	if requester.caFile != db.caFile || requester.certFile != db.clientCertFile || requester.keyFile != db.clientKeyFile {
		t.Fatalf("TLS reload paths ca=%q cert=%q key=%q", requester.caFile, requester.certFile, requester.keyFile)
	}
	failure := errors.New("synthetic invalid replacement")
	requester.reloadErr = failure
	if err := db.ReloadTLS(); !errors.Is(err, failure) {
		t.Fatalf("invalid TLS replacement error=%v", err)
	}
	if err := (*Database)(nil).ReloadTLS(); !errors.Is(err, ErrTLSReloadUnavailable) {
		t.Fatalf("nil database reload error=%v", err)
	}
	unsupported, err := newWithRequester("nekotori", &closeTrackingRequester{})
	if err != nil {
		t.Fatal(err)
	}
	if err := unsupported.ReloadTLS(); !errors.Is(err, ErrTLSReloadUnavailable) {
		t.Fatalf("unsupported requester reload error=%v", err)
	}
}

func (s *moderationIntegrationStub) Snapshot(_ context.Context, guildID, actorID, targetID string,
	action moderation.Action) (moderation.AuthorizationInput, error) {
	return moderation.AuthorizationInput{GuildID: guildID, OwnerID: "900", Action: action,
		Actor:  moderation.Member{ID: actorID, RoleIDs: []string{"moderator"}},
		Target: moderation.Member{ID: targetID},
		Bot:    moderation.Member{ID: "800", RoleIDs: []string{"bot-role"}},
		Roles: []moderation.Role{{ID: guildID, Position: 0},
			{ID: "moderator", Position: 2, Permissions: discordgo.PermissionKickMembers},
			{ID: "bot-role", Position: 3, Permissions: discordgo.PermissionKickMembers}},
	}, nil
}

func (s *moderationIntegrationStub) Perform(_ context.Context, action moderation.DiscordAction) error {
	s.actions = append(s.actions, action)
	return nil
}

func (s *moderationIntegrationStub) CanViewModerationHistory(context.Context, string, string) error {
	return nil
}

func TestRemoteErrorIdentifiesOnlyConfirmedTransactionConflicts(t *testing.T) {
	if !(&RemoteError{Code: "TRANSACTION_CONFLICT"}).IsTransactionConflict() {
		t.Fatal("transaction conflict response was not identified")
	}
	for _, code := range []string{"COMMIT_UNKNOWN", "UNAVAILABLE", "IDEMPOTENCY_CONFLICT", ""} {
		if (&RemoteError{Code: code}).IsTransactionConflict() {
			t.Fatalf("error code %q was treated as a confirmed non-commit", code)
		}
	}
}

func TestCatalogStockBoundsAreValidated(t *testing.T) {
	for _, item := range []struct {
		limit, remaining int64
		valid            bool
	}{
		{limit: 0, remaining: 0, valid: true},
		{limit: 1, remaining: 0, valid: true},
		{limit: 1, remaining: 1, valid: true},
		{limit: 1_000_000_000, remaining: 1_000_000_000, valid: true},
		{limit: -1, remaining: 0},
		{limit: 1_000_000_001, remaining: 0},
		{limit: 1, remaining: -1},
		{limit: 1, remaining: 2},
		{limit: 0, remaining: 1},
	} {
		if got := validStock(item.limit, item.remaining); got != item.valid {
			t.Errorf("validStock(%d, %d)=%v, want %v", item.limit, item.remaining, got, item.valid)
		}
	}
}

func TestAuthenticatedNekoDBProtocolIntegration(t *testing.T) {
	root := t.TempDir()
	caCert, caKey, caPEM := makeTestCA(t)
	caPath := filepath.Join(root, "ca.pem")
	writeTestFile(t, caPath, caPEM)
	serverCertPath, serverKeyPath := issueTestCertificate(t, root, caCert, caKey, "server", "nekodb.test", "")
	clientCertPath, clientKeyPath := issueTestCertificate(t, root, caCert, caKey, "client", "", "nekotori")

	storeKey := []byte("0123456789abcdef0123456789abcdef")
	storeKeyID := "nekotori-integration-v1"
	keyring, err := storage.NewKeyring(storeKeyID, map[string][]byte{storeKeyID: storeKey}, "")
	if err != nil {
		t.Fatal(err)
	}
	store, err := storage.OpenWithKeyring(filepath.Join(root, "test.wal"), keyring)
	if err != nil {
		t.Fatal(err)
	}
	commandEngine, err := nekodbcommand.New(store)
	if err != nil {
		t.Fatal(err)
	}
	definitions := []nekodbcommand.Definition{
		{Name: "daily", Version: 1, Kind: nekodbcommand.KindDaily, Enabled: true, DailyReward: 100,
			CooldownMS: int64(24 * time.Hour / time.Millisecond)},
		{Name: "weekly", Version: 1, Kind: nekodbcommand.KindWeekly, Enabled: true, RewardAmount: 500,
			CooldownMS: int64(7 * 24 * time.Hour / time.Millisecond)},
		{Name: "work", Version: 1, Kind: nekodbcommand.KindWork, Enabled: true, RewardAmount: 25,
			CooldownMS: int64(time.Hour / time.Millisecond)},
		{Name: "fishing", Version: 1, Kind: nekodbcommand.KindFishing, Enabled: true, CooldownMS: int64(time.Hour / time.Millisecond),
			RewardOutcomes: []nekodbcommand.RewardOutcome{{ID: "moon-carp", Name: "Moon Carp", Amount: 20, Weight: 1}}},
		{Name: "mining", Version: 1, Kind: nekodbcommand.KindMining, Enabled: true, CooldownMS: int64(time.Hour / time.Millisecond),
			RewardOutcomes: []nekodbcommand.RewardOutcome{{ID: "silver-ore", Name: "Silver Ore", Amount: 12, Weight: 1}}},
		{Name: "rob", Version: 1, Kind: nekodbcommand.KindRob, Enabled: true, CooldownMS: int64(time.Hour / time.Millisecond),
			RobSuccessBPS: 10_000, RobMaxAmount: 100},
		{Name: "balance", Version: 1, Kind: nekodbcommand.KindBalance, Enabled: true},
		{Name: "profile", Version: 1, Kind: nekodbcommand.KindProfile, Enabled: true},
		{Name: "bank", Version: 1, Kind: nekodbcommand.KindBank, Enabled: true},
		{Name: "bounty", Version: 1, Kind: nekodbcommand.KindBounty, Enabled: true, BountyMaxReward: 500},
		{Name: "giveaway", Version: 1, Kind: nekodbcommand.KindGiveaway, Enabled: true, GiveawayMaxReward: 500},
		{Name: "crypto", Version: 1, Kind: nekodbcommand.KindCrypto, Enabled: true,
			CryptoAssets: []nekodbeconomy.CryptoDefinition{{ID: "moonstone", Name: "Moonstone", PriceNekoCoins: 10}}},
		{Name: "firma", Version: 1, Kind: nekodbcommand.KindCompany, Enabled: true,
			CompanyAssets: []nekodbeconomy.CompanyAssetDefinition{
				{ID: "moon-bakery", Name: "Moon Bakery", FoundingCost: 30, DailyRevenue: 12},
				{ID: "tea-house", Name: "Tea House", FoundingCost: 20, DailyRevenue: 10,
					UpgradeBaseCost: 10, UpgradeCostStep: 5, RevenuePerLevel: 2, MaxLevel: 3},
			}},
		{Name: "pay", Version: 1, Kind: nekodbcommand.KindTransfer, Enabled: true},
		{Name: "buy", Version: 1, Kind: nekodbcommand.KindPurchase, Enabled: true,
			CalendarCommand: "collection",
			Products: []nekodbcommand.Product{{ID: "dynamic-cup", Name: "Dynamic Tea Cup", Price: 10, StockLimit: 5,
				Pricing: &nekodbeconomy.PriceRule{Step: 2, Floor: 5, Ceiling: 20}},
				{ID: "tea-cup", Name: "Royal Tea Cup", Price: 35, StockLimit: 2},
				{ID: "storybook", Name: "Storybook", Price: 55, PreviewURL: "https://cdn.example.test/items/storybook.png"},
				{ID: "zz-nails", Name: "Ribbon Nails", Price: 40, CollectionID: "everyday", Category: "nails",
					NailDesign: &nekodbv1.NailDesign{Colors: []string{"#B7D6F2", "#F3E8FF"}, Shape: "almond", Length: "short",
						Design: "Ribbon shimmer", Finish: "pearl", Rarity: "rare", Season: "winter"}}}},
		{Name: "wardrobe", Version: 1, Kind: nekodbcommand.KindWardrobe, Enabled: true,
			Products: []nekodbcommand.Product{{ID: "tea-cup", Name: "Royal Tea Cup", Slot: "accessory"},
				{ID: "zz-nails", Name: "Ribbon Nails", Slot: "nails"}}},
		{Name: "transform", Version: 1, Kind: nekodbcommand.KindTransformation, Enabled: true, Transformations: []nekodbcommand.TransformationVariant{
			{ID: "mooncat", Name: "Moonlit Neko", Ears: "silver", Tail: "ribbon", Outfit: "starlight"},
			{ID: "sakura", Name: "Sakura Neko", Ears: "blossom", Tail: "petal", Outfit: "spring"},
			{ID: "midnight", Name: "Midnight Neko", Ears: "velvet", Tail: "star", Outfit: "midnight"},
			{ID: "snowbell", Name: "Snowbell Neko", Ears: "snow", Tail: "bell", Outfit: "winter"},
		}},
		{Name: "collection", Version: 1, Kind: nekodbcommand.KindFashionCalendar, Enabled: true,
			Calendar: &nekodbcommand.FashionCalendar{TimeZone: "Europe/Berlin", Region: "de", DefaultCollection: "everyday",
				Guilds: []nekodbcommand.GuildCalendarSettings{{GuildID: "223456789012345678", TimeZone: "America/Los_Angeles", Region: "us",
					DefaultCollection: "west-coast"}},
				Seasons: []nekodbcommand.SeasonRange{{Name: "winter", StartDate: "10-01", EndDate: "03-31"}},
				Segments: []nekodbcommand.DaySegment{{Name: "day", StartTime: "06:00", EndTime: "18:00"},
					{Name: "evening", StartTime: "18:00", EndTime: "22:00"}, {Name: "night", StartTime: "22:00", EndTime: "06:00"}},
				Rules: []nekodbcommand.CollectionRule{{GuildID: "123456789012345678", CollectionID: "always", Name: "Royal Season", Priority: 100},
					{GuildID: "323456789012345678", CollectionID: "everyday", Name: "Everyday"}}}},
		{Name: "inventory", Version: 1, Kind: nekodbcommand.KindInventory, Enabled: true},
		{Name: "refund", Version: 1, Kind: nekodbcommand.KindRefund, Enabled: true},
		{Name: "experience", Version: 1, Kind: nekodbcommand.KindExperience, Enabled: true,
			RewardAmount: 10, CooldownMS: int64(time.Minute / time.Millisecond)},
		{Name: "achievements", Version: 1, Kind: nekodbcommand.KindAchievements, Enabled: true,
			Achievements: []nekodbeconomy.AchievementDefinition{{ID: "first-steps", Name: "First Steps",
				RequiredExperience: 1, RewardNekoCoins: 25}}},
		{Name: "career", Version: 1, Kind: nekodbcommand.KindCareer, Enabled: true,
			CareerSwitchCooldownMS: int64(24 * time.Hour / time.Millisecond), Careers: []nekodbcommand.CareerTrack{
				{Code: "ballet", Name: "Ballet", Actions: []nekodbcommand.CareerAction{
					{Code: "class", Name: "Ballet class", Experience: 100, Reward: 50, CooldownMS: 60_000},
					{Code: "showcase", Name: "Royal showcase", Experience: 10, Reward: 5, CooldownMS: 60_000, RequiredLevel: 2,
						RequiredItemID: "tea-cup", Prerequisites: []nekodbcommand.CareerPrerequisite{{CareerCode: "ballet", ActionCode: "class"}}},
				}},
				{Code: "volleyball", Name: "Volleyball", Actions: []nekodbcommand.CareerAction{{Code: "court-practice", Name: "Court practice", Experience: 12, Reward: 15, CooldownMS: 60_000}}},
				{Code: "cheer", Name: "Cheer", Actions: []nekodbcommand.CareerAction{{Code: "squad-practice", Name: "Squad practice", Experience: 8, Reward: 10, CooldownMS: 60_000}}},
			}},
		{Name: "moderation-case", Version: 1, Kind: nekodbcommand.KindModerationCase, Enabled: true},
		{Name: "modmail", Version: 1, Kind: nekodbcommand.KindModmailSession, Enabled: true},
		{Name: "modmail-transcript", Version: 1, Kind: nekodbcommand.KindModmailTranscript, Enabled: true,
			TranscriptRetentionMS: int64(30 * 24 * time.Hour / time.Millisecond)},
		{Name: "modmail-outbox", Version: 1, Kind: nekodbcommand.KindModmailOutbox, Enabled: true},
		{Name: "social", Version: 1, Kind: nekodbcommand.KindSocial, Enabled: true,
			SocialCooldownMS: int64(time.Second / time.Millisecond)},
		{Name: "relationship", Version: 1, Kind: nekodbcommand.KindRelationship, Enabled: true},
		{Name: "persona-mention", Version: 1, Kind: nekodbcommand.KindPersonaResponse, Enabled: true,
			ResponseVariants: []nekodbcommand.PersonaResponseVariant{{ID: "welcome", Context: "mention",
				Text: "A configured response from NekoDB. ♡", Weight: 1},
				{ID: "german", Context: "mention", Locale: "de", Text: "Eine konfigurierte Antwort von NekoDB. ♡", Weight: 1},
				{ID: "swiss-german", Context: "mention", Locale: "de-CH", Text: "Eine Schweizer Antwort von NekoDB. ♡", Weight: 1}}},
	}
	for _, definition := range definitions {
		if _, err := commandEngine.PutDefinition("nekotori", "nekotori", definition); err != nil {
			t.Fatalf("seed synthetic test command %q: %v", definition.Name, err)
		}
	}
	if _, err := store.Compact(storeKey); err != nil {
		t.Fatalf("upgrade synthetic test store for bounded AutoMod receipts: %v", err)
	}
	if store.KeyID() != storeKeyID {
		t.Fatalf("compacted integration store key ID=%q, want %q", store.KeyID(), storeKeyID)
	}
	defer store.Close()
	principals := loadExampleNekoDBPrincipals(t)
	svc, err := nekodbserver.New(nekodbserver.Config{
		Address: "127.0.0.1:0", ServerCertFile: serverCertPath, ServerKeyFile: serverKeyPath,
		ClientCAFile: caPath, MaxConnections: 8, RequestsPerMinute: 1000,
		ReadTimeout: time.Second * 15, WriteTimeout: time.Second * 15,
		Principals: principals,
	}, store)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveResult := make(chan error, 1)
	go func() { serveResult <- svc.Serve(listener) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = svc.Shutdown(ctx)
		select {
		case <-serveResult:
		case <-time.After(3 * time.Second):
			t.Error("NekoDB test server did not stop")
		}
	})

	endpoint := "tls://" + listener.Addr().String()
	parsed, err := url.Parse(endpoint)
	if err != nil {
		t.Fatal(err)
	}
	db, err := New(config.Config{
		DatabaseURL: endpoint, DatabaseAddress: parsed.Host, DatabaseName: "nekodb.test",
		DatabaseNamespace: "nekotori", DatabaseCA: caPath, ClientCert: clientCertPath,
		ClientKey: clientKeyPath, DatabaseTimeout: 15 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := db.Health(ctx); err != nil {
		t.Fatalf("mTLS health request failed: %v", err)
	}
	// Vector storage uses the same TLS identity, namespace binding, encrypted
	// store, and explicit operation grants as the existing database adapter.
	const vectorGuildID = "823456789012345690"
	if collection, duplicate, err := db.CreateVectorCollection(ctx, vectorGuildID, "profile-vectors", 3,
		"vector-collection-create", "vector-collection-idem"); err != nil || duplicate || collection.Count != 0 {
		t.Fatalf("create vector collection over mTLS: collection=%+v duplicate=%v err=%v", collection, duplicate, err)
	}
	for index, vector := range [][]float32{{1, 0, 0}, {0.8, 0.2, 0}, {0, 1, 0}} {
		id := []string{"member-a", "member-b", "member-c"}[index]
		if _, duplicate, err := db.UpsertVector(ctx, vectorGuildID, "profile-vectors", id, vector,
			"vector-upsert-"+id, "vector-upsert-idem-"+id); err != nil || duplicate {
			t.Fatalf("upsert vector %q over mTLS: duplicate=%v err=%v", id, duplicate, err)
		}
	}
	if _, duplicate, err := db.UpsertVector(ctx, vectorGuildID, "profile-vectors", "member-a", []float32{1, 0, 0},
		"vector-upsert-member-a-retry", "vector-upsert-idem-member-a"); err != nil || !duplicate {
		t.Fatalf("idempotent vector retry over mTLS: duplicate=%v err=%v", duplicate, err)
	}
	if _, _, err := db.UpsertVector(ctx, vectorGuildID, "profile-vectors", "member-a", []float32{0, 1, 0},
		"vector-upsert-member-a-conflict", "vector-upsert-idem-member-a"); err == nil {
		t.Fatal("conflicting vector payload reused an idempotency key")
	}
	vectorResults, err := db.SearchVectors(ctx, vectorGuildID, "profile-vectors", []float32{1, 0, 0}, "cosine", 2, "vector-search")
	if err != nil || len(vectorResults) != 2 || vectorResults[0].ID != "member-a" || vectorResults[1].ID != "member-b" {
		t.Fatalf("exact vector search over mTLS: results=%+v err=%v", vectorResults, err)
	}
	if _, err := db.SearchVectors(ctx, "923456789012345690", "profile-vectors", []float32{1, 0, 0}, "cosine", 2, "vector-search-other-guild"); err == nil {
		t.Fatal("vector search found a collection from another guild")
	}
	vectorRecord, err := db.GetVector(ctx, vectorGuildID, "profile-vectors", "member-b", "vector-get")
	if err != nil || len(vectorRecord.Values) != 3 || vectorRecord.Values[0] != 0.8 {
		t.Fatalf("get vector over mTLS: record=%+v err=%v", vectorRecord, err)
	}
	if deleted, duplicate, err := db.DeleteVector(ctx, vectorGuildID, "profile-vectors", "member-c", "vector-delete", "vector-delete-idem"); err != nil || !deleted || duplicate {
		t.Fatalf("delete vector over mTLS: deleted=%v duplicate=%v err=%v", deleted, duplicate, err)
	}
	// Exercise the real Tori command registry through the authenticated NekoDB
	// client, server, and encrypted store rather than substituting an executor.
	economyRegistry, err := commands.DefaultRegistry(db)
	if err != nil {
		t.Fatal(err)
	}
	companyGuildID, companyUserID := "823456789012345678", "823456789012345679"
	companyDailyContext := commands.WithInvocation(ctx, commands.Invocation{GuildID: companyGuildID, UserID: companyUserID,
		RequestID: "823456789012345680"})
	if _, handled, err := economyRegistry.Execute(companyDailyContext, "daily", nil); err != nil || !handled {
		t.Fatalf("seed company portfolio wallet over mTLS: handled=%v err=%v", handled, err)
	}
	companyFoundContext := commands.WithInvocation(ctx, commands.Invocation{GuildID: companyGuildID, UserID: companyUserID,
		RequestID: "823456789012345681"})
	companyFound, handled, err := economyRegistry.Execute(companyFoundContext, "firmen", []string{"gründen", "tea-house", "Moonlight", "Tea"})
	if err != nil || !handled || !strings.Contains(companyFound, "Moonlight Tea") || !strings.Contains(companyFound, "20 Neko Coins") {
		t.Fatalf("company portfolio founding through mTLS=%q handled=%v err=%v", companyFound, handled, err)
	}
	companyFoundReplay, handled, err := economyRegistry.Execute(companyFoundContext, "firmen", []string{"found", "tea-house", "Moonlight", "Tea"})
	if err != nil || !handled || !strings.Contains(companyFoundReplay, "already recorded") {
		t.Fatalf("company portfolio idempotent replay=%q handled=%v err=%v", companyFoundReplay, handled, err)
	}
	companyCatalog, handled, err := economyRegistry.Execute(companyDailyContext, "firmen", []string{"katalog"})
	if err != nil || !handled || !strings.Contains(companyCatalog, "tea-house") || !strings.Contains(companyCatalog, "Moonlight Tea") ||
		!strings.Contains(companyCatalog, "moon-bakery") {
		t.Fatalf("company portfolio catalog through mTLS=%q handled=%v err=%v", companyCatalog, handled, err)
	}
	companyCollectContext := commands.WithInvocation(ctx, commands.Invocation{GuildID: companyGuildID, UserID: companyUserID,
		RequestID: "823456789012345682"})
	companyIncome, handled, err := economyRegistry.Execute(companyCollectContext, "firmen", []string{"collect", "tea-house"})
	if err != nil || !handled || !strings.Contains(companyIncome, "10 Neko Coins") {
		t.Fatalf("company portfolio income through mTLS=%q handled=%v err=%v", companyIncome, handled, err)
	}
	companyIncomeReplay, handled, err := economyRegistry.Execute(companyCollectContext, "firmen", []string{"collect", "tea-house"})
	if err != nil || !handled || !strings.Contains(companyIncomeReplay, "already recorded") {
		t.Fatalf("company portfolio income replay=%q handled=%v err=%v", companyIncomeReplay, handled, err)
	}
	companyHistory, err := db.HistoryPage(ctx, companyGuildID, companyUserID, "", 10)
	if err != nil || len(companyHistory.Entries) != 3 || companyHistory.Entries[0].Kind != "company-revenue" ||
		companyHistory.Entries[1].Kind != "company-found" || companyHistory.Entries[2].Kind != "daily" {
		t.Fatalf("company portfolio ledger history=%+v err=%v", companyHistory, err)
	}
	companyAudit, err := db.ReconcileWallet(ctx, companyGuildID, companyUserID)
	if err != nil || !companyAudit.Consistent || companyAudit.LedgerEntries != 3 {
		t.Fatalf("company portfolio wallet audit=%+v err=%v", companyAudit, err)
	}
	dailyInvocation := commands.WithInvocation(ctx, commands.Invocation{
		GuildID: "223456789012345678", UserID: "923456789012345678", RequestID: "723456789012345680",
	})
	dailyMessage, handled, err := economyRegistry.Execute(dailyInvocation, "daily", nil)
	if err != nil || !handled || dailyMessage != persona.DailyReward("723456789012345680", 100, 100, 1) {
		t.Fatalf("daily command through authenticated NekoDB integration=%q handled=%v err=%v", dailyMessage, handled, err)
	}
	dailyReplay, handled, err := economyRegistry.Execute(dailyInvocation, "daily", nil)
	if err != nil || !handled || dailyReplay != "That claim is already on record: 100 Neko Coins were awarded. Your current balance is 100 Neko Coins, with a 1-day streak. Were you hoping I wouldn't notice? 🖤" {
		t.Fatalf("daily command idempotent replay=%q handled=%v err=%v", dailyReplay, handled, err)
	}
	otherGuildInvocation := commands.WithInvocation(ctx, commands.Invocation{
		GuildID: "423456789012345678", UserID: "923456789012345678", RequestID: "723456789012345681",
	})
	otherGuildDaily, handled, err := economyRegistry.Execute(otherGuildInvocation, "daily", nil)
	if err != nil || !handled || otherGuildDaily != persona.DailyReward("723456789012345681", 100, 100, 1) {
		t.Fatalf("daily command crossed guild boundary: %q handled=%v err=%v", otherGuildDaily, handled, err)
	}
	firstGuildBalance, err := db.Balance(ctx, "223456789012345678", "923456789012345678")
	if err != nil || firstGuildBalance != 100 {
		t.Fatalf("first guild daily balance=%d err=%v", firstGuildBalance, err)
	}
	secondGuildBalance, err := db.Balance(ctx, "423456789012345678", "923456789012345678")
	if err != nil || secondGuildBalance != 100 {
		t.Fatalf("second guild daily balance=%d err=%v", secondGuildBalance, err)
	}
	achievementRegistry, err := commands.DefaultRegistry(db)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := db.Experience(ctx, "223456789012345678", "923456789012345678", "623456789012345680"); err != nil {
		t.Fatalf("seed achievement XP over mTLS: %v", err)
	}
	achievementContext := commands.WithInvocation(ctx, commands.Invocation{GuildID: "223456789012345678",
		UserID: "923456789012345678", RequestID: "623456789012345681"})
	achievementList, handled, err := achievementRegistry.ExecuteRich(achievementContext, "achievements", nil)
	if err != nil || !handled || achievementList.Embed == nil || len(achievementList.Embed.Fields) != 1 ||
		!strings.Contains(achievementList.Embed.Fields[0].Value, "Unlocked") {
		t.Fatalf("achievements list over mTLS=%+v handled=%v err=%v", achievementList, handled, err)
	}
	achievementClaim, handled, err := achievementRegistry.ExecuteRich(achievementContext, "achievements", []string{"first-steps"})
	if err != nil || !handled || achievementClaim.Embed == nil || !strings.Contains(achievementClaim.Embed.Description, "25 Neko Coins") {
		t.Fatalf("achievement reward over mTLS=%+v handled=%v err=%v", achievementClaim, handled, err)
	}
	achievementReplay, handled, err := achievementRegistry.ExecuteRich(achievementContext, "achievements", []string{"first-steps"})
	if err != nil || !handled || achievementReplay.Embed == nil || !strings.Contains(achievementReplay.Embed.Description, "already recorded") {
		t.Fatalf("achievement idempotent retry over mTLS=%+v handled=%v err=%v", achievementReplay, handled, err)
	}
	achievementBalance, err := db.Balance(ctx, "223456789012345678", "923456789012345678")
	if err != nil || achievementBalance != 125 {
		t.Fatalf("achievement NekoCoin balance=%d err=%v", achievementBalance, err)
	}
	otherGuildAchievements, _, err := db.Achievement(ctx, "423456789012345678", "923456789012345678", "list", "", "623456789012345682", "")
	if err != nil || otherGuildAchievements.Items[0].Unlocked || otherGuildAchievements.Items[0].Claimed {
		t.Fatalf("achievement leaked across guilds: %+v err=%v", otherGuildAchievements, err)
	}
	cryptoMarketMessage, handled, err := economyRegistry.Execute(dailyInvocation, "crypto", []string{"market"})
	if err != nil || !handled || !strings.Contains(cryptoMarketMessage, "10 Neko Coins per unit") {
		t.Fatalf("crypto market over mTLS=%q handled=%v err=%v", cryptoMarketMessage, handled, err)
	}
	cryptoBuyContext := commands.WithInvocation(ctx, commands.Invocation{GuildID: "223456789012345678", UserID: "923456789012345678",
		RequestID: "723456789012345689"})
	cryptoBuyMessage, handled, err := economyRegistry.Execute(cryptoBuyContext, "crypto", []string{"buy", "moonstone", "3"})
	if err != nil || !handled || !strings.Contains(cryptoBuyMessage, "3 units") {
		t.Fatalf("crypto buy over mTLS=%q handled=%v err=%v", cryptoBuyMessage, handled, err)
	}
	cryptoReplay, handled, err := economyRegistry.Execute(cryptoBuyContext, "crypto", []string{"buy", "moonstone", "3"})
	if err != nil || !handled || !strings.Contains(cryptoReplay, "already recorded") {
		t.Fatalf("crypto idempotent retry=%q handled=%v err=%v", cryptoReplay, handled, err)
	}
	cryptoWallet, handled, err := economyRegistry.Execute(dailyInvocation, "crypto", []string{"wallet"})
	if err != nil || !handled || !strings.Contains(cryptoWallet, "3 units") || !strings.Contains(cryptoWallet, "Neko Coins wallet: 95") {
		t.Fatalf("crypto wallet over mTLS=%q handled=%v err=%v", cryptoWallet, handled, err)
	}
	cryptoSellContext := commands.WithInvocation(ctx, commands.Invocation{GuildID: "223456789012345678", UserID: "923456789012345678",
		RequestID: "723456789012345690"})
	cryptoSell, handled, err := economyRegistry.Execute(cryptoSellContext, "crypto", []string{"sell", "moonstone", "1"})
	if err != nil || !handled || !strings.Contains(cryptoSell, "Your wallet now holds 105 Neko Coins") {
		t.Fatalf("crypto sell over mTLS=%q handled=%v err=%v", cryptoSell, handled, err)
	}
	otherGuildWallet, err := db.CryptoMarket(ctx, "423456789012345678", "923456789012345678", "wallet", "", 0, "crypto-other-guild", "")
	if err != nil || otherGuildWallet.CryptoMarket == nil || len(otherGuildWallet.CryptoMarket.Holdings) != 0 {
		t.Fatalf("crypto guild isolation wallet=%+v err=%v", otherGuildWallet.CryptoMarket, err)
	}
	bountyCreateContext := commands.WithInvocation(ctx, commands.Invocation{GuildID: "623456789012345678", UserID: "723456789012345681",
		RequestID: "723456789012345682"})
	if _, _, _, _, err := db.Daily(ctx, "623456789012345678", "723456789012345681", "723456789012345685"); err != nil {
		t.Fatalf("seed bounty creator wallet: %v", err)
	}
	bountyMessage, handled, err := economyRegistry.Execute(bountyCreateContext, "bounty", []string{"create", "60", "Find", "the", "silver", "bell"})
	if err != nil || !handled || !strings.Contains(bountyMessage, "escrowed") {
		t.Fatalf("bounty create through mTLS integration=%q handled=%v err=%v", bountyMessage, handled, err)
	}
	bountyID := ""
	for _, field := range strings.Fields(bountyMessage) {
		if len(field) == 18 && strings.HasPrefix(field, "`") && strings.HasSuffix(field, "`") {
			bountyID = strings.Trim(field, "`")
		}
	}
	if bountyID == "" {
		t.Fatalf("bounty response omitted ID: %q", bountyMessage)
	}
	claimContext := commands.WithInvocation(ctx, commands.Invocation{GuildID: "623456789012345678", UserID: "823456789012345681", RequestID: "723456789012345683"})
	claimMessage, handled, err := economyRegistry.Execute(claimContext, "bounty", []string{"claim", bountyID})
	if err != nil || !handled || !strings.Contains(claimMessage, "claimed") {
		t.Fatalf("bounty claim through mTLS integration=%q handled=%v err=%v", claimMessage, handled, err)
	}
	approveMessage, handled, err := economyRegistry.Execute(commands.WithInvocation(ctx, commands.Invocation{GuildID: "623456789012345678",
		UserID: "723456789012345681", RequestID: "723456789012345684"}), "bounty", []string{"approve", bountyID})
	if err != nil || !handled || !strings.Contains(approveMessage, "approved") {
		t.Fatalf("bounty approve through mTLS integration=%q handled=%v err=%v", approveMessage, handled, err)
	}
	creatorBalance, err := db.Balance(ctx, "623456789012345678", "723456789012345681")
	if err != nil || creatorBalance != 40 {
		t.Fatalf("bounty escrow creator balance=%d err=%v", creatorBalance, err)
	}
	claimantBalance, err := db.Balance(ctx, "623456789012345678", "823456789012345681")
	if err != nil || claimantBalance != 60 {
		t.Fatalf("bounty payout claimant balance=%d err=%v", claimantBalance, err)
	}
	giveawayCreateContext := commands.WithInvocation(ctx, commands.Invocation{GuildID: "623456789012345678", UserID: "723456789012345681",
		RequestID: "723456789012345686"})
	giveawayMessage, handled, err := economyRegistry.Execute(giveawayCreateContext, "giveaway", []string{"create", "25", "Moonlight tea"})
	if err != nil || !handled || !strings.Contains(giveawayMessage, "held in escrow") {
		t.Fatalf("giveaway create through mTLS integration=%q handled=%v err=%v", giveawayMessage, handled, err)
	}
	giveawayID := ""
	for _, field := range strings.Fields(giveawayMessage) {
		if len(field) == 18 && strings.HasPrefix(field, "`") && strings.HasSuffix(field, "`") {
			giveawayID = strings.Trim(field, "`")
		}
	}
	if giveawayID == "" {
		t.Fatalf("giveaway response omitted ID: %q", giveawayMessage)
	}
	entryContext := commands.WithInvocation(ctx, commands.Invocation{GuildID: "623456789012345678", UserID: "823456789012345681",
		RequestID: "723456789012345687"})
	entryMessage, handled, err := economyRegistry.Execute(entryContext, "giveaway", []string{"enter", giveawayID})
	if err != nil || !handled || !strings.Contains(entryMessage, "entered") {
		t.Fatalf("giveaway enter=%q handled=%v err=%v", entryMessage, handled, err)
	}
	endContext := commands.WithInvocation(ctx, commands.Invocation{GuildID: "623456789012345678", UserID: "723456789012345681",
		RequestID: "723456789012345688"})
	winnerMessage, handled, err := economyRegistry.Execute(endContext, "giveaway", []string{"end", giveawayID})
	if err != nil || !handled || !strings.Contains(winnerMessage, "complete") || !strings.Contains(winnerMessage, "823456789012345681") {
		t.Fatalf("giveaway end over mTLS=%q handled=%v err=%v", winnerMessage, handled, err)
	}
	winnerReplay, handled, err := economyRegistry.Execute(endContext, "giveaway", []string{"end", giveawayID})
	if err != nil || !handled || !strings.Contains(winnerReplay, "already recorded") {
		t.Fatalf("giveaway replay=%q handled=%v err=%v", winnerReplay, handled, err)
	}
	giveawayWinnerBalance, err := db.Balance(ctx, "623456789012345678", "823456789012345681")
	if err != nil || giveawayWinnerBalance != 85 {
		t.Fatalf("giveaway winner balance=%d err=%v", giveawayWinnerBalance, err)
	}
	careerProfile, _, _, err := db.Career(ctx, "223456789012345678", "323456789012345678", "profile", "", "", "")
	if err != nil || len(careerProfile.Careers) != 3 || careerProfile.SelectedCode != "" {
		t.Fatalf("career profile over authenticated adapter=%+v err=%v", careerProfile, err)
	}
	careerRequestID := "423456789012345678"
	_, selected, careerDuplicate, err := db.Career(ctx, "223456789012345678", "323456789012345678", "select", "ballet", "", careerRequestID)
	if err != nil || careerDuplicate || selected == nil || selected.CareerCode != "ballet" {
		t.Fatalf("career selection over authenticated adapter=%+v duplicate=%v err=%v", selected, careerDuplicate, err)
	}
	if _, _, _, err := db.Career(ctx, "223456789012345678", "323456789012345678", "practice", "", "showcase", "523456789012345679"); err != ErrCareerActionLocked {
		t.Fatalf("locked career action adapter error=%v", err)
	}
	careerRegistry, err := commands.DefaultRegistry(db)
	if err != nil {
		t.Fatal(err)
	}
	careerDefinition, exists := careerRegistry.Definition("career")
	if !exists || len(careerDefinition.Options) != 3 || !careerDefinition.Options[0].Required || !careerDefinition.Ephemeral {
		t.Fatalf("career slash command definition=%+v exists=%v", careerDefinition, exists)
	}
	lockedProfileMessage, handled, err := careerRegistry.Execute(commands.WithInvocation(ctx, commands.Invocation{GuildID: "223456789012345678",
		UserID: "323456789012345678"}), "career", []string{"profile"})
	if err != nil || !handled || !strings.Contains(lockedProfileMessage, "Royal showcase — reach level 2 equip tea-cup complete class in ballet") {
		t.Fatalf("locked career profile response=%q handled=%v err=%v", lockedProfileMessage, handled, err)
	}
	practiceContext := commands.WithInvocation(ctx, commands.Invocation{GuildID: "223456789012345678",
		UserID: "323456789012345678", RequestID: "523456789012345680"})
	lockedMessage, handled, err := careerRegistry.Execute(commands.WithInvocation(ctx, commands.Invocation{GuildID: "223456789012345678",
		UserID: "323456789012345678", RequestID: "523456789012345679"}), "career", []string{"practice", "", "showcase"})
	if err != nil || !handled || !strings.Contains(lockedMessage, "still locked") {
		t.Fatalf("locked career action response=%q handled=%v err=%v", lockedMessage, handled, err)
	}
	practiceMessage, handled, err := careerRegistry.Execute(practiceContext, "career", []string{"practice", "", "class"})
	if err != nil || !handled || !strings.Contains(practiceMessage, "+100 XP and +50 Neko Coins") {
		t.Fatalf("career practice via shared command registry=%q handled=%v err=%v", practiceMessage, handled, err)
	}
	replayMessage, handled, err := careerRegistry.Execute(practiceContext, "career", []string{"practice", "", "class"})
	if err != nil || !handled || !strings.Contains(replayMessage, "already recorded") {
		t.Fatalf("career practice replay via shared command registry=%q handled=%v err=%v", replayMessage, handled, err)
	}
	profileAfterLevel, _, _, err := db.Career(ctx, "223456789012345678", "323456789012345678", "profile", "", "", "")
	if err != nil || profileAfterLevel.Careers[0].Level != 2 || profileAfterLevel.Careers[0].Actions[1].Unlocked ||
		profileAfterLevel.Careers[0].Actions[1].ItemEquipped || !profileAfterLevel.Careers[0].Actions[1].PrerequisitesMet ||
		len(profileAfterLevel.Careers[0].Actions[1].MissingPrerequisites) != 0 {
		t.Fatalf("career profile after level gate=%+v err=%v", profileAfterLevel, err)
	}
	_, purchasePrice, walletBalance, _, duplicatePurchase, err := db.Purchase(ctx, "223456789012345678", "323456789012345678", "tea-cup", "523456789012345682")
	if err != nil || duplicatePurchase || purchasePrice != 35 || walletBalance != 15 {
		t.Fatalf("required career item purchase price=%d balance=%d duplicate=%v err=%v", purchasePrice, walletBalance, duplicatePurchase, err)
	}
	if _, duplicateEquip, err := db.SetWardrobeSlot(ctx, "223456789012345678", "323456789012345678", "accessory", "tea-cup", "523456789012345683"); err != nil || duplicateEquip {
		t.Fatalf("required career item equip duplicate=%v err=%v", duplicateEquip, err)
	}
	profileAfterUnlock, _, _, err := db.Career(ctx, "223456789012345678", "323456789012345678", "profile", "", "", "")
	if err != nil || !profileAfterUnlock.Careers[0].Actions[1].PrerequisitesMet ||
		!profileAfterUnlock.Careers[0].Actions[1].ItemEquipped || !profileAfterUnlock.Careers[0].Actions[1].Unlocked ||
		!profileAfterUnlock.Careers[0].Actions[1].Available {
		t.Fatalf("career profile after level unlock=%+v err=%v", profileAfterUnlock, err)
	}
	showcaseMessage, handled, err := careerRegistry.Execute(commands.WithInvocation(ctx, commands.Invocation{GuildID: "223456789012345678",
		UserID: "323456789012345678", RequestID: "523456789012345681"}), "career", []string{"practice", "", "showcase"})
	if err != nil || !handled || !strings.Contains(showcaseMessage, "+10 XP and +5 Neko Coins") {
		t.Fatalf("unlocked career action response=%q handled=%v err=%v", showcaseMessage, handled, err)
	}
	commandName, commandArgs, matched := commands.ParsePrefix("nya!career profile", "999999999999999999")
	if !matched || commandName != "career" || len(commandArgs) != 1 {
		t.Fatalf("career prefix parse name=%q args=%v matched=%v", commandName, commandArgs, matched)
	}
	profileContext := commands.WithInvocation(ctx, commands.Invocation{GuildID: "223456789012345678", UserID: "323456789012345678"})
	profileMessage, handled, err := careerRegistry.Execute(profileContext, commandName, commandArgs)
	if err != nil || !handled || !strings.Contains(profileMessage, "Selected career: **ballet**") {
		t.Fatalf("career prefix execution=%q handled=%v err=%v", profileMessage, handled, err)
	}
	otherGuildProfile, _, _, err := db.Career(ctx, "423456789012345678", "323456789012345678", "profile", "", "", "")
	if err != nil || otherGuildProfile.SelectedCode != "" || otherGuildProfile.Careers[0].Experience != 0 {
		t.Fatalf("career data crossed guild boundary: %+v err=%v", otherGuildProfile, err)
	}
	rotatedCertPath, rotatedKeyPath := issueTestCertificate(t, root, caCert, caKey, "rotated-client", "", "nekotori")
	rotatedCert, err := os.ReadFile(rotatedCertPath)
	if err != nil {
		t.Fatal(err)
	}
	rotatedKey, err := os.ReadFile(rotatedKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, clientCertPath, []byte("invalid replacement certificate"))
	if err := db.ReloadTLS(); err == nil {
		t.Fatal("invalid replacement TLS identity was accepted")
	}
	if err := db.Health(ctx); err != nil {
		t.Fatalf("previous identity stopped working after failed reload: %v", err)
	}
	writeTestFile(t, clientCertPath, rotatedCert)
	writeTestFile(t, clientKeyPath, rotatedKey)
	if err := db.ReloadTLS(); err != nil {
		t.Fatalf("reload rotated client identity: %v", err)
	}
	if err := db.Health(ctx); err != nil {
		t.Fatalf("health request with rotated client identity failed: %v", err)
	}
	personaText, err := db.MentionResponse(ctx, "123456789012345678", "223456789012345678", "423456789012345678")
	if err != nil || personaText != "A configured response from NekoDB. ♡" {
		t.Fatalf("mTLS data-driven persona response=%q err=%v", personaText, err)
	}
	localizedPersonaText, err := db.MentionResponseForLocale(ctx, "123456789012345678", "223456789012345678", "423456789012345679", "de-CH")
	if err != nil || localizedPersonaText != "Eine Schweizer Antwort von NekoDB. ♡" {
		t.Fatalf("mTLS localized persona response=%q err=%v", localizedPersonaText, err)
	}
	languageFallbackText, err := db.MentionResponseForLocale(ctx, "123456789012345678", "223456789012345678", "423456789012345680", "de-AT")
	if err != nil || languageFallbackText != "Eine konfigurierte Antwort von NekoDB. ♡" {
		t.Fatalf("mTLS persona language fallback=%q err=%v", languageFallbackText, err)
	}
	const socialGuild = "123456789012345678"
	const socialActor = "223456789012345678"
	const socialRecipient = "323456789012345678"
	if _, err := db.SetSocialConsent(ctx, socialGuild, socialActor, true, "social-consent-actor"); err != nil {
		t.Fatalf("mTLS social actor consent: %v", err)
	}
	if _, err := db.SetSocialConsent(ctx, socialGuild, socialRecipient, true, "social-consent-recipient"); err != nil {
		t.Fatalf("mTLS social recipient consent: %v", err)
	}
	if duplicate, err := db.SetSocialConsent(ctx, socialGuild, socialActor, false, "social-consent-opt-out"); err != nil || duplicate {
		t.Fatalf("mTLS social opt-out duplicate=%v err=%v", duplicate, err)
	}
	if duplicate, err := db.SetSocialConsent(ctx, socialGuild, socialActor, true, "social-consent-actor"); err != nil || !duplicate {
		t.Fatalf("mTLS old social opt-in replay duplicate=%v err=%v", duplicate, err)
	}
	if _, err := db.ApplySocialAction(ctx, socialGuild, socialActor, socialRecipient, "hug", "social-hug-after-opt-out"); !errors.Is(err, ErrSocialConsentRequired) {
		t.Fatalf("mTLS action after old opt-in replay error=%v", err)
	}
	if _, err := db.SetSocialConsent(ctx, socialGuild, socialActor, true, "social-consent-actor-restored"); err != nil {
		t.Fatalf("mTLS social consent restore: %v", err)
	}
	if duplicate, err := db.ApplySocialAction(ctx, socialGuild, socialActor, socialRecipient, "hug", "social-hug-1"); err != nil || duplicate {
		t.Fatalf("mTLS social action duplicate=%v err=%v", duplicate, err)
	}
	if duplicate, err := db.ApplySocialAction(ctx, socialGuild, socialActor, socialRecipient, "hug", "social-hug-1"); err != nil || !duplicate {
		t.Fatalf("mTLS social replay duplicate=%v err=%v", duplicate, err)
	}
	if _, err := db.ApplySocialAction(ctx, socialGuild, socialActor, socialRecipient, "boop", "social-boop-1"); !errors.Is(err, ErrSocialCooldown) {
		t.Fatalf("mTLS social cooldown error=%v", err)
	}
	if _, err := db.ApplySocialAction(ctx, "423456789012345678", socialActor, socialRecipient, "hug", "social-other-guild"); !errors.Is(err, ErrSocialConsentRequired) {
		t.Fatalf("mTLS guild-scoped social consent error=%v", err)
	}
	proposal, found, duplicate, err := db.Relationship(ctx, socialGuild, socialActor, socialRecipient, "propose", "relationship-propose-1")
	if err != nil || !found || duplicate || proposal.Status != "pending" || proposal.ProposerID != socialActor || proposal.RecipientID != socialRecipient {
		t.Fatalf("mTLS relationship proposal=%+v found=%v duplicate=%v err=%v", proposal, found, duplicate, err)
	}
	proposalReplay, found, proposalDuplicate, err := db.Relationship(ctx, socialGuild, socialActor, socialRecipient, "propose", "relationship-propose-1")
	if err != nil || !found || !proposalDuplicate || proposalReplay.ID != proposal.ID {
		t.Fatalf("mTLS relationship replay=%+v found=%v duplicate=%v err=%v", proposalReplay, found, proposalDuplicate, err)
	}
	status, found, _, err := db.Relationship(ctx, socialGuild, socialRecipient, "", "get", "")
	if err != nil || !found || status.Status != "pending" || status.ID != proposal.ID {
		t.Fatalf("mTLS recipient relationship status=%+v found=%v err=%v", status, found, err)
	}
	accepted, found, duplicate, err := db.Relationship(ctx, socialGuild, socialRecipient, "", "accept", "relationship-accept-1")
	if err != nil || !found || duplicate || accepted.Status != "married" || accepted.ID != proposal.ID {
		t.Fatalf("mTLS relationship acceptance=%+v found=%v duplicate=%v err=%v", accepted, found, duplicate, err)
	}
	if _, found, _, err := db.Relationship(ctx, "423456789012345678", socialActor, "", "get", ""); err != nil || found {
		t.Fatalf("mTLS cross-guild relationship leaked found=%v err=%v", found, err)
	}
	ended, found, duplicate, err := db.Relationship(ctx, socialGuild, socialActor, "", "divorce", "relationship-divorce-1")
	if err != nil || !found || duplicate || ended.Status != "divorced" || ended.ID != proposal.ID {
		t.Fatalf("mTLS relationship divorce=%+v found=%v duplicate=%v err=%v", ended, found, duplicate, err)
	}
	autoModConfig, err := db.AutoModConfig(ctx, "123456789012345678")
	if err != nil || autoModConfig.Enabled || autoModConfig.Version != 0 {
		t.Fatalf("mTLS default AutoMod config=%+v err=%v", autoModConfig, err)
	}
	autoModConfig.Enabled = true
	autoModConfig.Rules = []nekodbv1.AutoModRule{{ID: "invite-link", Enabled: true, Threshold: 1}}
	autoModConfig, duplicateConfig, err := db.SetAutoModConfig(ctx, autoModConfig, 0, "automod-config-1")
	if err != nil || duplicateConfig || autoModConfig.Version != 1 || !autoModConfig.Enabled {
		t.Fatalf("mTLS set AutoMod config=%+v duplicate=%v err=%v", autoModConfig, duplicateConfig, err)
	}
	autoModEvent := nekodbv1.AutoModEvent{GuildID: "123456789012345678", MessageID: "423456789012345678",
		ChannelID: "523456789012345678", UserID: "623456789012345678", RuleID: "invite-link", ObservedAt: time.Now().UTC()}
	firstDetection, duplicateDetection, err := db.RecordAutoModDetection(ctx, autoModEvent)
	if err != nil || duplicateDetection || firstDetection.Ordinal != 1 {
		t.Fatalf("mTLS AutoMod detection=%+v duplicate=%v err=%v", firstDetection, duplicateDetection, err)
	}
	replayedDetection, duplicateDetection, err := db.RecordAutoModDetection(ctx, autoModEvent)
	if err != nil || !duplicateDetection || replayedDetection.Ordinal != firstDetection.Ordinal {
		t.Fatalf("mTLS AutoMod replay=%+v duplicate=%v err=%v", replayedDetection, duplicateDetection, err)
	}
	autoModHistory, err := db.RecentAutoModDetections(ctx, autoModEvent.GuildID, 10)
	if err != nil || len(autoModHistory) != 1 || autoModHistory[0].MessageID != autoModEvent.MessageID {
		t.Fatalf("mTLS AutoMod history=%+v err=%v", autoModHistory, err)
	}
	protocolClient, err := nekodbclient.New(nekodbclient.Config{Address: parsed.Host, ServerName: "nekodb.test",
		CAFile: caPath, ClientCert: clientCertPath, ClientKey: clientKeyPath, Timeout: 15 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer protocolClient.Close()
	clientConfig, err := protocolClient.AutoModConfig(ctx, "nekotori", "723456789012345678", "official-automod-read")
	if err != nil || clientConfig.Version != 0 {
		t.Fatalf("official client AutoMod config=%+v err=%v", clientConfig, err)
	}
	clientConfig.Enabled = true
	clientConfig.Rules = []nekodbv1.AutoModRule{{ID: "mention-burst", Enabled: true, Threshold: 5}}
	clientConfig, duplicateConfig, err = protocolClient.ConfigureAutoMod(ctx, "nekotori", clientConfig, 0,
		"official-automod-config-key", "official-automod-config")
	if err != nil || duplicateConfig || clientConfig.Version != 1 {
		t.Fatalf("official client AutoMod config=%+v duplicate=%v err=%v", clientConfig, duplicateConfig, err)
	}
	clientEvent := nekodbv1.AutoModEvent{GuildID: "723456789012345678", MessageID: "823456789012345678",
		ChannelID: "923456789012345678", UserID: "623456789012345678", RuleID: "mention-burst", ObservedAt: time.Now().UTC()}
	clientDetection, duplicateDetection, err := protocolClient.RecordAutoModDetection(ctx, "nekotori", clientEvent, "official-automod-event")
	if err != nil || duplicateDetection || clientDetection.Ordinal == 0 {
		t.Fatalf("official client detection=%+v duplicate=%v err=%v", clientDetection, duplicateDetection, err)
	}
	clientReplay, duplicateDetection, err := protocolClient.RecordAutoModDetection(ctx, "nekotori", clientEvent, "official-automod-event-retry")
	if err != nil || !duplicateDetection || clientReplay.Ordinal != clientDetection.Ordinal {
		t.Fatalf("official client replay=%+v duplicate=%v err=%v", clientReplay, duplicateDetection, err)
	}
	purgeIntent, purgeDuplicate, err := db.BeginModerationPurgeCase(ctx, "123456789012345678", "223456789012345678",
		"323456789012345678", "routine cleanup", 37, "purge-case-1")
	if err != nil || purgeDuplicate || purgeIntent.Action != "purge" || purgeIntent.PurgeLimit != 37 ||
		purgeIntent.TargetID != "323456789012345678" || purgeIntent.Status != nekodbv1.ModerationCaseStatusPending {
		t.Fatalf("NekoDB purge intent=%+v duplicate=%v err=%v", purgeIntent, purgeDuplicate, err)
	}
	if replay, duplicate, err := db.BeginModerationPurgeCase(ctx, purgeIntent.GuildID, purgeIntent.ActorID, purgeIntent.TargetID,
		purgeIntent.Reason, purgeIntent.PurgeLimit, "purge-case-1"); err != nil || !duplicate || replay != purgeIntent {
		t.Fatalf("NekoDB purge replay=%+v duplicate=%v err=%v", replay, duplicate, err)
	}
	purgeCompleted, _, err := db.CompleteModerationCase(ctx, purgeIntent.GuildID, purgeIntent.ActorID,
		"purge-case-1", "succeeded")
	if err != nil || purgeCompleted.PurgeLimit != 37 || purgeCompleted.Status != nekodbv1.ModerationCaseStatusSucceeded {
		t.Fatalf("NekoDB purge completion=%+v err=%v", purgeCompleted, err)
	}
	purgeHistory, err := db.ModerationHistory(ctx, purgeIntent.GuildID, 1)
	if err != nil || len(purgeHistory) != 1 || purgeHistory[0] != purgeCompleted {
		t.Fatalf("NekoDB purge history=%+v err=%v", purgeHistory, err)
	}
	memberID := "223456789012345678"
	modmailSession, sessionDuplicate, err := db.ModmailSession(ctx, "123456789012345678", memberID, memberID, "receive", "323456789012345678")
	if err != nil || sessionDuplicate || modmailSession.State != "open" || modmailSession.Generation != 1 {
		t.Fatalf("NekoDB Modmail receive session=%+v duplicate=%v err=%v", modmailSession, sessionDuplicate, err)
	}
	if replay, sessionDuplicate, err := db.ModmailSession(ctx, "123456789012345678", memberID, memberID, "receive", "323456789012345678"); err != nil || !sessionDuplicate || replay.Generation != 1 {
		t.Fatalf("NekoDB Modmail replay session=%+v duplicate=%v err=%v", replay, sessionDuplicate, err)
	}
	if duplicate, err := db.AppendModmailTranscript(ctx, "123456789012345678", memberID, 1,
		"623456789012345678", memberID, "member", "A private synthetic Modmail message."); err != nil || duplicate {
		t.Fatalf("NekoDB Modmail transcript append duplicate=%v err=%v", duplicate, err)
	}
	if duplicate, err := db.AppendModmailTranscript(ctx, "123456789012345678", memberID, 1,
		"623456789012345678", memberID, "member", "A private synthetic Modmail message."); err != nil || !duplicate {
		t.Fatalf("NekoDB Modmail transcript replay duplicate=%v err=%v", duplicate, err)
	}
	transcript, err := db.ReadModmailTranscript(ctx, "123456789012345678", "423456789012345678", memberID, 1, "", 8)
	if err != nil || len(transcript.Entries) != 1 || transcript.Entries[0].Content != "A private synthetic Modmail message." ||
		transcript.Entries[0].MessageID != "623456789012345678" {
		t.Fatalf("NekoDB Modmail transcript=%+v err=%v", transcript, err)
	}
	delivery := nekodbv1.ModmailDeliveryMessage{GuildID: "123456789012345678", MessageID: "723456789012345678",
		MemberID: memberID, Username: "Synthetic Neko", Content: "A private queued delivery.", Timestamp: time.Now().UTC(),
		Attachments: []nekodbv1.ModmailDeliveryAttachment{{Name: "note.txt", URL: "https://cdn.discordapp.com/attachments/1/2/note.txt"}}}
	if duplicate, err := db.EnqueueModmailDelivery(ctx, delivery); err != nil || duplicate {
		t.Fatalf("NekoDB Modmail delivery enqueue duplicate=%t err=%v", duplicate, err)
	}
	if duplicate, err := db.EnqueueModmailDelivery(ctx, delivery); err != nil || !duplicate {
		t.Fatalf("NekoDB Modmail delivery replay duplicate=%t err=%v", duplicate, err)
	}
	changedDelivery := delivery
	changedDelivery.Content = "Changed synthetic content"
	if _, err := db.EnqueueModmailDelivery(ctx, changedDelivery); err == nil {
		t.Fatal("NekoDB accepted changed content for an existing source message")
	}
	pendingDelivery, found, err := db.GetModmailDelivery(ctx, delivery.GuildID, "423456789012345678", delivery.MessageID)
	if err != nil || !found || pendingDelivery.State != "pending" || pendingDelivery.Message.Content != delivery.Content {
		t.Fatalf("NekoDB Modmail pending delivery read=%+v found=%t err=%v", pendingDelivery, found, err)
	}
	claimedDelivery, found, err := db.ClaimModmailDelivery(ctx, delivery.GuildID, "423456789012345678", "client-claim-1")
	if err != nil || !found || claimedDelivery.Message.MessageID != delivery.MessageID || claimedDelivery.Message.Content != delivery.Content {
		t.Fatalf("NekoDB Modmail delivery claim=%+v found=%t err=%v", claimedDelivery, found, err)
	}
	if err := db.ResolveModmailDelivery(ctx, delivery.GuildID, "423456789012345678", delivery.MessageID,
		"client-claim-1", "delivered", "823456789012345678", "923456789012345678"); err != nil {
		t.Fatalf("resolve NekoDB Modmail delivery: %v", err)
	}
	deliveredReceipt, found, err := db.GetModmailDelivery(ctx, delivery.GuildID, "423456789012345678", delivery.MessageID)
	if err != nil || !found || deliveredReceipt.State != "delivered" || deliveredReceipt.Message.Content != "" ||
		deliveredReceipt.ChannelMessageID != "923456789012345678" {
		t.Fatalf("NekoDB Modmail delivered receipt read=%+v found=%t err=%v", deliveredReceipt, found, err)
	}
	if _, found, err := db.ClaimModmailDelivery(ctx, delivery.GuildID, "423456789012345678", "client-claim-2"); err != nil || found {
		t.Fatalf("completed NekoDB Modmail delivery was claimable again found=%t err=%v", found, err)
	}
	modmailSession, sessionDuplicate, err = db.ModmailSession(ctx, "123456789012345678", "423456789012345678", memberID, "assign", "523456789012345678")
	if err != nil || sessionDuplicate || modmailSession.AssignedTo != "423456789012345678" {
		t.Fatalf("NekoDB Modmail assign session=%+v duplicate=%v err=%v", modmailSession, sessionDuplicate, err)
	}
	_, _, err = db.ModmailSession(ctx, "223456789012345678", "423456789012345678", memberID, "get", "")
	// An unknown guild-scoped session is returned as NOT_FOUND.
	var remote *RemoteError
	if !errors.As(err, &remote) || remote.Code != "NOT_FOUND" {
		t.Fatalf("cross-guild Modmail read should not reveal another session: %v", err)
	}
	registry, err := commands.DefaultRegistry(db)
	if err != nil {
		t.Fatal(err)
	}
	const socialCommandGuild = "523456789012345678"
	const socialCommandActor = "623456789012345678"
	const socialCommandRecipient = "723456789012345678"
	for _, member := range []string{socialCommandActor, socialCommandRecipient} {
		if _, err := db.SetSocialConsent(ctx, socialCommandGuild, member, true, "registry-consent-"+member); err != nil {
			t.Fatalf("consent for command integration member %s: %v", member, err)
		}
	}
	socialCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: socialCommandGuild, UserID: socialCommandActor,
		RequestID: "registry-social-action", GuildMemberCheck: &testGuildMemberChecker{guildID: socialCommandGuild, userID: socialCommandRecipient}})
	socialName, socialArgs, matched := commands.ParsePrefix("nya!social highfive <@"+socialCommandRecipient+">", "bot")
	socialResponse, handled, err := registry.Execute(socialCtx, socialName, socialArgs)
	if !matched || !handled || err != nil || socialResponse != "A high five was shared!" {
		t.Fatalf("mTLS Neko-Tori social command=%q handled=%v matched=%v err=%v", socialResponse, handled, matched, err)
	}
	proposeCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: socialCommandGuild, UserID: socialCommandActor,
		RequestID: "registry-relationship-proposal", GuildMemberCheck: &testGuildMemberChecker{guildID: socialCommandGuild, userID: socialCommandRecipient}})
	marryName, marryArgs, matched := commands.ParsePrefix("nya!marry propose <@"+socialCommandRecipient+">", "bot")
	marryResponse, handled, err := registry.Execute(proposeCtx, marryName, marryArgs)
	if !matched || !handled || err != nil || !strings.Contains(marryResponse, "must accept") {
		t.Fatalf("mTLS relationship proposal command=%q handled=%v matched=%v err=%v", marryResponse, handled, matched, err)
	}
	acceptCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: socialCommandGuild, UserID: socialCommandRecipient, RequestID: "registry-relationship-accept"})
	acceptResponse, handled, err := registry.Execute(acceptCtx, "marry", []string{"accept"})
	if !handled || err != nil || !strings.Contains(acceptResponse, "now active") {
		t.Fatalf("mTLS relationship acceptance command=%q handled=%v err=%v", acceptResponse, handled, err)
	}
	marriageResponse, handled, err := registry.Execute(acceptCtx, "marriage", nil)
	if !handled || err != nil || !strings.Contains(marriageResponse, "active in this server") {
		t.Fatalf("mTLS marriage status command=%q handled=%v err=%v", marriageResponse, handled, err)
	}
	transformCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "123456789012345678", UserID: "223456789012345678", RequestID: "transform-integration-1"})
	transformText, handled, err := registry.Execute(transformCtx, "transform", []string{"random"})
	if err != nil || !handled || !strings.Contains(transformText, "one hour") {
		t.Fatalf("transform command=%q handled=%t err=%v", transformText, handled, err)
	}
	replayedTransform, handled, err := registry.Execute(transformCtx, "transform", []string{"random"})
	if err != nil || !handled || !strings.Contains(replayedTransform, "already saved") {
		t.Fatalf("transform replay=%q handled=%t err=%v", replayedTransform, handled, err)
	}
	profileText, handled, err := registry.Execute(transformCtx, "nekoprofile", nil)
	if err != nil || !handled || !strings.Contains(profileText, "ears") || !strings.Contains(profileText, "ends <t:") {
		t.Fatalf("profile command=%q handled=%t err=%v", profileText, handled, err)
	}
	otherGuildLook, active, _, err := db.Transformation(ctx, "223456789012345678", "223456789012345678", "profile", "", "")
	if err != nil || active || otherGuildLook.Variant != "" {
		t.Fatalf("cross-guild transformation=%+v active=%t err=%v", otherGuildLook, active, err)
	}
	restoreCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "123456789012345678", UserID: "223456789012345678", RequestID: "transform-restore-1"})
	restoreText, handled, err := registry.Execute(restoreCtx, "restore-look", nil)
	if err != nil || !handled || !strings.Contains(restoreText, "usual look is back") {
		t.Fatalf("restore command=%q handled=%t err=%v", restoreText, handled, err)
	}
	profileAfterRestore, active, _, err := db.Transformation(ctx, "123456789012345678", "223456789012345678", "profile", "", "")
	if err != nil || active || profileAfterRestore.Variant != "" {
		t.Fatalf("post-restore profile=%+v active=%t err=%v", profileAfterRestore, active, err)
	}
	name, args, matched := commands.ParsePrefix("nya!db-health", "123")
	if !matched {
		t.Fatal("database health command did not parse")
	}
	commandResponse, handled, err := registry.Execute(ctx, name, args)
	if err != nil || !handled || commandResponse != "NekoDB is reachable, authenticated, and ready." {
		t.Fatalf("end-to-end command response=%q handled=%v err=%v", commandResponse, handled, err)
	}
	stats, err := db.Readiness(ctx)
	if err != nil || stats == nil || !validReadinessStats(*stats) {
		t.Fatalf("readiness stats=%+v err=%v", stats, err)
	}
	if stats.MaxLiveKeys < stats.LiveKeys || stats.MaxReceipts < stats.Receipts || stats.MaxWALBytes < stats.WALBytes {
		t.Fatalf("NekoDB readiness omitted or violated storage limits: %+v", stats)
	}
	const collectionName = "integration/collections"
	if result, err := db.HashSet(ctx, "123456789012345678", collectionName, "theme", []byte("ice-blue"), "hash-write-1"); err != nil || result.Duplicate {
		t.Fatalf("NekoDB hash set result=%+v err=%v", result, err)
	}
	if value, found, err := db.HashGet(ctx, "123456789012345678", collectionName, "theme"); err != nil || !found || string(value) != "ice-blue" {
		t.Fatalf("NekoDB hash read value=%q found=%v err=%v", value, found, err)
	}
	if result, err := db.HashSet(ctx, "223456789012345678", collectionName, "theme", []byte("rose"), "hash-write-other-guild"); err != nil || result.Duplicate {
		t.Fatalf("NekoDB other-guild hash set result=%+v err=%v", result, err)
	}
	if value, found, err := db.HashGet(ctx, "223456789012345678", collectionName, "theme"); err != nil || !found || string(value) != "rose" {
		t.Fatalf("NekoDB other-guild hash read value=%q found=%v err=%v", value, found, err)
	}
	if deleted, result, err := db.HashDelete(ctx, "123456789012345678", collectionName, "theme", "hash-delete-1"); err != nil || !deleted || result.Duplicate {
		t.Fatalf("NekoDB hash delete deleted=%v result=%+v err=%v", deleted, result, err)
	}
	if deleted, result, err := db.HashDelete(ctx, "123456789012345678", collectionName, "theme", "hash-delete-1"); err != nil || !deleted || !result.Duplicate {
		t.Fatalf("NekoDB hash-delete replay deleted=%v result=%+v err=%v", deleted, result, err)
	}
	if value, found, err := db.HashGet(ctx, "123456789012345678", collectionName, "theme"); err != nil || found || value != nil {
		t.Fatalf("NekoDB deleted hash field value=%q found=%v err=%v", value, found, err)
	}
	if value, found, err := db.HashGet(ctx, "223456789012345678", collectionName, "theme"); err != nil || !found || string(value) != "rose" {
		t.Fatalf("NekoDB hash delete crossed guild boundary value=%q found=%v err=%v", value, found, err)
	}
	if _, err := db.HashSet(ctx, "123456789012345678", collectionName, "theme", []byte("changed"), "hash-write-1"); !isRemoteCode(err, "IDEMPOTENCY_CONFLICT") {
		t.Fatalf("NekoDB changed hash replay error=%v", err)
	}
	if changed, result, err := db.SetAdd(ctx, "123456789012345678", collectionName, "favorite-item", "set-add-1"); err != nil || !changed || result.Duplicate {
		t.Fatalf("NekoDB set add changed=%v result=%+v err=%v", changed, result, err)
	}
	if changed, result, err := db.SetAdd(ctx, "123456789012345678", collectionName, "favorite-item", "set-add-1"); err != nil || !changed || !result.Duplicate {
		t.Fatalf("NekoDB set replay changed=%v result=%+v err=%v", changed, result, err)
	}
	if exists, err := db.SetContains(ctx, "123456789012345678", collectionName, "favorite-item"); err != nil || !exists {
		t.Fatalf("NekoDB set contains=%v err=%v", exists, err)
	}
	if members, err := db.SetMembers(ctx, "123456789012345678", collectionName); err != nil || len(members) != 1 || members[0] != "favorite-item" {
		t.Fatalf("NekoDB set members=%v err=%v", members, err)
	}
	if changed, result, err := db.SetRemove(ctx, "123456789012345678", collectionName, "favorite-item", "set-remove-1"); err != nil || !changed || result.Duplicate {
		t.Fatalf("NekoDB set remove changed=%v result=%+v err=%v", changed, result, err)
	}
	if changed, result, err := db.SetRemove(ctx, "123456789012345678", collectionName, "favorite-item", "set-remove-1"); err != nil || !changed || !result.Duplicate {
		t.Fatalf("NekoDB set-remove replay changed=%v result=%+v err=%v", changed, result, err)
	}
	if exists, err := db.SetContains(ctx, "123456789012345678", collectionName, "favorite-item"); err != nil || exists {
		t.Fatalf("NekoDB removed set member still exists=%v err=%v", exists, err)
	}
	if result, err := db.ListPushBack(ctx, "123456789012345678", collectionName, []byte("event-one"), "list-push-1"); err != nil || result.Duplicate {
		t.Fatalf("NekoDB list push result=%+v err=%v", result, err)
	}
	if length, err := db.ListLength(ctx, "123456789012345678", collectionName); err != nil || length != 1 {
		t.Fatalf("NekoDB list length=%d err=%v", length, err)
	}
	if item, found, err := db.ListGet(ctx, "123456789012345678", collectionName, 0); err != nil || !found || string(item) != "event-one" {
		t.Fatalf("NekoDB list item=%q found=%v err=%v", item, found, err)
	}
	if item, found, result, err := db.ListPopFront(ctx, "123456789012345678", collectionName, "list-pop-1"); err != nil || !found || string(item) != "event-one" || result.Duplicate {
		t.Fatalf("NekoDB list pop item=%q found=%v result=%+v err=%v", item, found, result, err)
	}
	if item, found, result, err := db.ListPopFront(ctx, "123456789012345678", collectionName, "list-pop-1"); err != nil || !found || string(item) != "event-one" || !result.Duplicate {
		t.Fatalf("NekoDB list pop replay item=%q found=%v result=%+v err=%v", item, found, result, err)
	}
	if result, err := db.ListPushFront(ctx, "123456789012345678", collectionName, []byte("event-two"), "list-push-front-1"); err != nil || result.Duplicate {
		t.Fatalf("NekoDB list push-front result=%+v err=%v", result, err)
	}
	if result, err := db.ListPushBack(ctx, "123456789012345678", collectionName, []byte("event-three"), "list-push-back-2"); err != nil || result.Duplicate {
		t.Fatalf("NekoDB list push-back result=%+v err=%v", result, err)
	}
	if length, err := db.ListLength(ctx, "123456789012345678", collectionName); err != nil || length != 2 {
		t.Fatalf("NekoDB list length after pushes=%d err=%v", length, err)
	}
	if item, found, result, err := db.ListPopBack(ctx, "123456789012345678", collectionName, "list-pop-back-1"); err != nil || !found || string(item) != "event-three" || result.Duplicate {
		t.Fatalf("NekoDB list pop-back item=%q found=%v result=%+v err=%v", item, found, result, err)
	}
	if item, found, result, err := db.ListPopBack(ctx, "123456789012345678", collectionName, "list-pop-back-1"); err != nil || !found || string(item) != "event-three" || !result.Duplicate {
		t.Fatalf("NekoDB list pop-back replay item=%q found=%v result=%+v err=%v", item, found, result, err)
	}
	if item, found, err := db.ListGet(ctx, "123456789012345678", collectionName, 0); err != nil || !found || string(item) != "event-two" {
		t.Fatalf("NekoDB list front item=%q found=%v err=%v", item, found, err)
	}
	statsContext := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "admin-1",
		Administrator: true, RequestID: "db-stats-interaction"})
	statsResponse, handled, err := registry.Execute(statsContext, "db-stats", nil)
	if err != nil || !handled || !strings.Contains(statsResponse, "NekoDB storage capacity") ||
		!strings.Contains(statsResponse, "WAL:") {
		t.Fatalf("mTLS-backed db-stats response=%q handled=%v err=%v", statsResponse, handled, err)
	}
	if value, found, err := db.Get(ctx, "profile/user-1"); err != nil || found || value != nil {
		t.Fatalf("initial get value=%q found=%v err=%v", value, found, err)
	}
	payload := []byte(`{"ribbons":100,"level":2}`)
	first, err := db.Put(ctx, "profile/user-1", payload, "daily-guild1-user1-2026-11-28")
	if err != nil || first.Duplicate || first.Sequence == 0 {
		t.Fatalf("first put=%+v err=%v", first, err)
	}
	putReplay, err := db.Put(ctx, "profile/user-1", payload, "daily-guild1-user1-2026-11-28")
	if err != nil || !putReplay.Duplicate || putReplay.Sequence != first.Sequence {
		t.Fatalf("idempotent retry=%+v err=%v", putReplay, err)
	}
	if _, err := db.Put(ctx, "profile/user-1", []byte(`{"ribbons":200}`), "daily-guild1-user1-2026-11-28"); !isRemoteCode(err, "IDEMPOTENCY_CONFLICT") {
		t.Fatalf("changed retry error=%v", err)
	}
	value, found, err := db.Get(ctx, "profile/user-1")
	if err != nil || !found || string(value) != string(payload) {
		t.Fatalf("stored value=%q found=%v err=%v", value, found, err)
	}
	if _, err := db.Delete(ctx, "profile/user-1", "delete-profile-1"); err != nil {
		t.Fatal(err)
	}
	if _, found, err := db.Get(ctx, "profile/user-1"); err != nil || found {
		t.Fatalf("deleted record found=%v err=%v", found, err)
	}

	const guildID = "123456789012345678"
	const otherGuildID = "223456789012345678"
	const setName = "royal-ribbons"
	changed, addResult, err := db.SortedSetAdd(ctx, guildID, setName, "323456789012345678", 50, "score-guild-1-user-1")
	if err != nil || !changed || addResult.Duplicate || addResult.Sequence == 0 {
		t.Fatalf("sorted-set add changed=%v result=%+v err=%v", changed, addResult, err)
	}
	replayed, replayResult, err := db.SortedSetAdd(ctx, guildID, setName, "323456789012345678", 50, "score-guild-1-user-1")
	if err != nil || !replayed || !replayResult.Duplicate || replayResult.Sequence != addResult.Sequence {
		t.Fatalf("sorted-set retry changed=%v result=%+v err=%v", replayed, replayResult, err)
	}
	if _, _, err := db.SortedSetAdd(ctx, guildID, setName, "323456789012345678", 51, "score-guild-1-user-1"); !isRemoteCode(err, "IDEMPOTENCY_CONFLICT") {
		t.Fatalf("sorted-set changed-payload retry error=%v", err)
	}
	if _, _, err := db.SortedSetAdd(ctx, guildID, setName, "423456789012345678", 75, "score-guild-1-user-2"); err != nil {
		t.Fatalf("second sorted-set add: %v", err)
	}
	if _, _, err := db.SortedSetAdd(ctx, otherGuildID, setName, "323456789012345678", 99, "score-guild-1-user-1"); err != nil {
		t.Fatalf("other-guild sorted-set add: %v", err)
	}
	if score, exists, err := db.SortedSetScore(ctx, guildID, setName, "323456789012345678"); err != nil || !exists || score != 50 {
		t.Fatalf("sorted-set score=%d exists=%v err=%v", score, exists, err)
	}
	members, err := db.SortedSetMembers(ctx, guildID, setName)
	if err != nil || len(members) != 2 || members[0].Member != "323456789012345678" || members[1].Score != 75 {
		t.Fatalf("sorted-set members=%+v err=%v", members, err)
	}
	minScore, maxScore := int64(60), int64(80)
	ranged, err := db.SortedSetRange(ctx, guildID, setName, &minScore, &maxScore, 1)
	if err != nil || len(ranged) != 1 || ranged[0].Member != "423456789012345678" {
		t.Fatalf("sorted-set range=%+v err=%v", ranged, err)
	}
	otherGuildMembers, err := db.SortedSetMembers(ctx, otherGuildID, setName)
	if err != nil || len(otherGuildMembers) != 1 || otherGuildMembers[0].Score != 99 {
		t.Fatalf("other-guild sorted-set members=%+v err=%v", otherGuildMembers, err)
	}
	removed, removeResult, err := db.SortedSetRemove(ctx, guildID, setName, "323456789012345678", "remove-score-guild-1-user-1")
	if err != nil || !removed || removeResult.Duplicate {
		t.Fatalf("sorted-set remove changed=%v result=%+v err=%v", removed, removeResult, err)
	}

	const counterName = "royal-ribbons-total"
	if value, exists, err := db.CounterGet(ctx, guildID, counterName); err != nil || exists || value != 0 {
		t.Fatalf("new counter value=%d exists=%v err=%v", value, exists, err)
	}
	counter, counterResult, err := db.CounterAdd(ctx, guildID, counterName, 100, "ribbon-credit-1")
	if err != nil || counter != 100 || counterResult.Duplicate {
		t.Fatalf("counter add value=%d result=%+v err=%v", counter, counterResult, err)
	}
	counter, counterReplayResult, err := db.CounterAdd(ctx, guildID, counterName, 100, "ribbon-credit-1")
	if err != nil || counter != 100 || !counterReplayResult.Duplicate || counterReplayResult.Sequence != counterResult.Sequence {
		t.Fatalf("counter replay value=%d result=%+v err=%v", counter, counterReplayResult, err)
	}
	if _, _, err := db.CounterAdd(ctx, guildID, counterName, 101, "ribbon-credit-1"); !isRemoteCode(err, "IDEMPOTENCY_CONFLICT") {
		t.Fatalf("changed counter replay error=%v", err)
	}
	counter, exists, err = db.CounterGet(ctx, guildID, counterName)
	if err != nil || !exists || counter != 100 {
		t.Fatalf("counter read value=%d exists=%v err=%v", counter, exists, err)
	}
	if _, _, err := db.CounterAdd(ctx, otherGuildID, counterName, -25, "ribbon-credit-1"); err != nil {
		t.Fatalf("same idempotency key in another guild: %v", err)
	}
	if counter, exists, err := db.CounterGet(ctx, otherGuildID, counterName); err != nil || !exists || counter != -25 {
		t.Fatalf("other guild counter value=%d exists=%v err=%v", counter, exists, err)
	}
	if value, exists, err := db.CountingGet(ctx, guildID); err != nil || exists || value != 0 {
		t.Fatalf("counting initial value=%d exists=%v err=%v", value, exists, err)
	}
	if value, err := db.CountingAdd(ctx, guildID, "523456789012345678", 1); err != nil || value != 1 {
		t.Fatalf("counting add value=%d err=%v", value, err)
	}
	if value, err := db.CountingAdd(ctx, guildID, "523456789012345678", 1); err != nil || value != 1 {
		t.Fatalf("counting replay value=%d err=%v", value, err)
	}
	if value, exists, err := db.CountingGet(ctx, guildID); err != nil || !exists || value != 1 {
		t.Fatalf("counting persisted value=%d exists=%v err=%v", value, exists, err)
	}

	dailyName, dailyArgs, matched := commands.ParsePrefix("nya!daily", "123")
	if !matched {
		t.Fatal("daily prefix command did not parse")
	}
	dailyCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "discord-message-100"})
	dailyResponse, handled, err := registry.Execute(dailyCtx, dailyName, dailyArgs)
	if err != nil || !handled || dailyResponse != persona.DailyReward("discord-message-100", 100, 100, 1) {
		t.Fatalf("daily command response=%q handled=%v err=%v", dailyResponse, handled, err)
	}
	replayResponse, handled, err := registry.Execute(dailyCtx, dailyName, dailyArgs)
	if err != nil || !handled || replayResponse != "That claim is already on record: 100 Neko Coins were awarded. Your current balance is 100 Neko Coins, with a 1-day streak. Were you hoping I wouldn't notice? 🖤" {
		t.Fatalf("daily replay response=%q handled=%v err=%v", replayResponse, handled, err)
	}
	if !strings.Contains(replayResponse, "already on record") {
		t.Fatal("replayed interaction did not identify prior durable claim")
	}
	outcome, amount, balance, gatheringDuplicate, err := db.GatheringReward(ctx, "fishing", "123456789012345678", "223456789012345678", "fish-request-1")
	if err != nil || outcome != "Moon Carp" || amount != 20 || balance != 20 || gatheringDuplicate {
		t.Fatalf("mTLS fishing result=%q amount=%d balance=%d duplicate=%v err=%v", outcome, amount, balance, gatheringDuplicate, err)
	}
	replayedOutcome, replayedAmount, replayedBalance, replayedDuplicate, err := db.GatheringReward(ctx, "fishing", "123456789012345678", "223456789012345678", "fish-request-1")
	if err != nil || replayedOutcome != outcome || replayedAmount != amount || replayedBalance != balance || !replayedDuplicate {
		t.Fatalf("mTLS fishing replay=%q amount=%d balance=%d duplicate=%v err=%v", replayedOutcome, replayedAmount, replayedBalance, replayedDuplicate, err)
	}
	minedOutcome, minedAmount, minedBalance, minedDuplicate, err := db.GatheringReward(ctx, "mining", "123456789012345678", "223456789012345678", "mine-request-1")
	if err != nil || minedOutcome != "Silver Ore" || minedAmount != 12 || minedBalance != 32 || minedDuplicate {
		t.Fatalf("mTLS mining result=%q amount=%d balance=%d duplicate=%v err=%v", minedOutcome, minedAmount, minedBalance, minedDuplicate, err)
	}
	weeklyCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "discord-weekly-100"})
	weeklyResponse, handled, err := registry.Execute(weeklyCtx, "weekly", nil)
	if err != nil || !handled || weeklyResponse != "You received 500 Neko Coins from your weekly reward! Your balance is 600." {
		t.Fatalf("weekly command response=%q handled=%v err=%v", weeklyResponse, handled, err)
	}
	weeklyReplay, handled, err := registry.Execute(weeklyCtx, "weekly", nil)
	if err != nil || !handled || weeklyReplay != "That weekly reward was already recorded. Your balance is 600 Neko Coins." {
		t.Fatalf("weekly replay response=%q handled=%v err=%v", weeklyReplay, handled, err)
	}
	weeklyCooldownCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "discord-weekly-101"})
	weeklyCooldown, handled, err := registry.Execute(weeklyCooldownCtx, "weekly", nil)
	if err != nil || !handled || weeklyCooldown != "Your weekly reward is not ready yet. Please come back after its cooldown." {
		t.Fatalf("weekly cooldown response=%q handled=%v err=%v", weeklyCooldown, handled, err)
	}
	workCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "discord-work-100"})
	workResponse, handled, err := registry.Execute(workCtx, "work", nil)
	if err != nil || !handled || workResponse != "You received 25 Neko Coins from your work reward! Your balance is 625." {
		t.Fatalf("work command response=%q handled=%v err=%v", workResponse, handled, err)
	}
	workReplay, handled, err := registry.Execute(workCtx, "work", nil)
	if err != nil || !handled || workReplay != "That work reward was already recorded. Your balance is 625 Neko Coins." {
		t.Fatalf("work replay response=%q handled=%v err=%v", workReplay, handled, err)
	}
	workCooldownCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "discord-work-101"})
	workCooldown, handled, err := registry.Execute(workCooldownCtx, "work", nil)
	if err != nil || !handled || workCooldown != "Your work reward is not ready yet. Please come back after its cooldown." {
		t.Fatalf("work cooldown response=%q handled=%v err=%v", workCooldown, handled, err)
	}
	payUserID, recipientUserID := "111111111111111111", "222222222222222222"
	payDailyCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: payUserID, RequestID: "daily-before-transfer"})
	if response, handled, err := registry.Execute(payDailyCtx, "daily", nil); err != nil || !handled || response != persona.DailyReward("daily-before-transfer", 100, 100, 1) {
		t.Fatalf("fund transfer wallet response=%q handled=%v err=%v", response, handled, err)
	}
	payName, payArgs, matched := commands.ParsePrefix("nya!pay <@!222222222222222222> 40", "123")
	if !matched || payName != "pay" {
		t.Fatalf("pay prefix parse name=%q args=%v matched=%v", payName, payArgs, matched)
	}
	payCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: payUserID, RequestID: "discord-message-transfer-1"})
	payResponse, handled, err := registry.Execute(payCtx, payName, payArgs)
	if err != nil || !handled || payResponse != "Sent 40 Neko Coins to member `222222222222222222`. Your balance is 60." {
		t.Fatalf("pay end-to-end response=%q handled=%v err=%v", payResponse, handled, err)
	}
	replayedPay, handled, err := registry.Execute(payCtx, payName, payArgs)
	if err != nil || !handled || replayedPay != "That transfer was already recorded. Your balance is 60 Neko Coins." {
		t.Fatalf("replayed pay response=%q handled=%v err=%v", replayedPay, handled, err)
	}
	robGuild, robActor, robTarget := "623456789012345678", "723456789012345678", "823456789012345678"
	if _, _, _, duplicate, err := db.Daily(ctx, robGuild, robTarget, "robbery-target-seed"); err != nil || duplicate {
		t.Fatalf("seed robbery target duplicate=%v err=%v", duplicate, err)
	}
	robCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: robGuild, UserID: robActor,
		RequestID: "923456789012345678", GuildMemberCheck: &testGuildMemberChecker{guildID: robGuild, userID: robTarget}})
	robName, robArgs, matched := commands.ParsePrefix("nya!rob <@!"+robTarget+">", "bot")
	robResponse, handled, err := registry.Execute(robCtx, robName, robArgs)
	if !matched || !handled || err != nil || !strings.Contains(robResponse, "got away with 100 Neko Coins") {
		t.Fatalf("mTLS robbery command response=%q handled=%v matched=%v err=%v", robResponse, handled, matched, err)
	}
	replayedRob, handled, err := registry.Execute(robCtx, robName, robArgs)
	if err != nil || !handled || !strings.Contains(replayedRob, "already recorded") {
		t.Fatalf("mTLS robbery replay response=%q handled=%v err=%v", replayedRob, handled, err)
	}
	robActorBalance, err := db.Balance(ctx, robGuild, robActor)
	if err != nil || robActorBalance != 100 {
		t.Fatalf("rob actor wallet=%d err=%v", robActorBalance, err)
	}
	robTargetBalance, err := db.Balance(ctx, robGuild, robTarget)
	if err != nil || robTargetBalance != 0 {
		t.Fatalf("rob target wallet=%d err=%v", robTargetBalance, err)
	}
	robLedger, err := db.HistoryPage(ctx, robGuild, robActor, "", 5)
	if err != nil || len(robLedger.Entries) != 1 || robLedger.Entries[0].Kind != "robbery" ||
		robLedger.Entries[0].WalletDelta != 100 || robLedger.Entries[0].CounterpartyID != robTarget {
		t.Fatalf("robbery wallet history=%+v err=%v", robLedger, err)
	}
	waterGuild := "923456789012345679"
	waterCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: waterGuild, UserID: robActor,
		RequestID: "923456789012345680"})
	waterName, waterArgs, matched := commands.ParsePrefix("nya!wateratree", "bot")
	waterResponse, handled, err := registry.Execute(waterCtx, waterName, waterArgs)
	if !matched || !handled || err != nil || !strings.Contains(waterResponse, "received 1 waterings") {
		t.Fatalf("mTLS wateratree response=%q handled=%v matched=%v err=%v", waterResponse, handled, matched, err)
	}
	replayedWater, handled, err := registry.Execute(waterCtx, waterName, waterArgs)
	if err != nil || !handled || !strings.Contains(replayedWater, "already counted") {
		t.Fatalf("mTLS wateratree replay response=%q handled=%v err=%v", replayedWater, handled, err)
	}
	waterValue, exists, err := db.CounterGet(ctx, waterGuild, "nekotori-water-tree-v1")
	if err != nil || !exists || waterValue != 1 {
		t.Fatalf("wateratree persisted counter=%d exists=%v err=%v", waterValue, exists, err)
	}
	otherWater, duplicateWater, err := db.WaterTreeCount(ctx, "823456789012345679", "923456789012345680")
	if err != nil || duplicateWater || otherWater != 1 {
		t.Fatalf("other-guild water counter=%d duplicate=%v err=%v", otherWater, duplicateWater, err)
	}
	waterValue, exists, err = db.CounterGet(ctx, waterGuild, "nekotori-water-tree-v1")
	if err != nil || !exists || waterValue != 1 {
		t.Fatalf("other guild watering crossed guild boundary: value=%d exists=%v err=%v", waterValue, exists, err)
	}
	if senderBalance, err := db.Balance(ctx, "guild-1", payUserID); err != nil || senderBalance != 60 {
		t.Fatalf("sender balance after protocol transfer=%d err=%v", senderBalance, err)
	}
	if recipientBalance, err := db.Balance(ctx, "guild-1", recipientUserID); err != nil || recipientBalance != 40 {
		t.Fatalf("recipient balance after protocol transfer=%d err=%v", recipientBalance, err)
	}
	historyGuild, historyUser, historyRecipient := "323456789012345678", "423456789012345678", "523456789012345678"
	if _, balance, _, duplicate, err := db.Daily(ctx, historyGuild, historyUser, "history-daily-1"); err != nil || duplicate || balance != 100 {
		t.Fatalf("ledger daily seed balance=%d duplicate=%v err=%v", balance, duplicate, err)
	}
	if senderBalance, recipientBalance, duplicate, err := db.Transfer(ctx, historyGuild, historyUser, historyRecipient, 40, "history-transfer-1"); err != nil || duplicate || senderBalance != 60 || recipientBalance != 40 {
		t.Fatalf("ledger transfer sender=%d recipient=%d duplicate=%v err=%v", senderBalance, recipientBalance, duplicate, err)
	}
	if _, _, duplicate, err := db.Transfer(ctx, historyGuild, historyUser, historyRecipient, 40, "history-transfer-1"); err != nil || !duplicate {
		t.Fatalf("ledger transfer replay duplicate=%v err=%v", duplicate, err)
	}
	ledger, err := db.HistoryPage(ctx, historyGuild, historyUser, "", 1)
	if err != nil || len(ledger.Entries) != 1 || !ledger.More || ledger.NextCursor == "" ||
		ledger.Entries[0].Kind != "transfer" || ledger.Entries[0].WalletDelta != -40 ||
		ledger.Entries[0].CounterpartyID != historyRecipient || ledger.Entries[0].WalletBalance != 60 {
		t.Fatalf("sender ledger page=%+v err=%v", ledger, err)
	}
	foreignCursor := ledger.NextCursor
	ledger, err = db.HistoryPage(ctx, historyGuild, historyUser, foreignCursor, 1)
	if err != nil || len(ledger.Entries) != 1 || ledger.Entries[0].Kind != "daily" ||
		ledger.Entries[0].WalletDelta != 100 || ledger.Entries[0].WalletBalance != 100 {
		t.Fatalf("sender ledger continuation=%+v err=%v", ledger, err)
	}
	recipientLedger, err := db.HistoryPage(ctx, historyGuild, historyRecipient, "", 5)
	if err != nil || len(recipientLedger.Entries) != 1 || recipientLedger.Entries[0].Kind != "transfer" ||
		recipientLedger.Entries[0].WalletDelta != 40 || recipientLedger.Entries[0].CounterpartyID != historyUser {
		t.Fatalf("recipient ledger=%+v err=%v", recipientLedger, err)
	}
	audit, err := db.ReconcileWallet(ctx, historyGuild, historyUser)
	if err != nil || !audit.Consistent || audit.LedgerEntries != 2 || audit.GuildID != historyGuild || audit.UserID != historyUser {
		t.Fatalf("wallet audit=%+v err=%v", audit, err)
	}
	auditCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: historyGuild, UserID: historyUser, Administrator: true, PrivateResponse: true})
	auditResponse, handled, err := registry.Execute(auditCtx, "wallet-audit", nil)
	if err != nil || !handled || auditResponse != "Your Neko Coins ledger is consistent. Verified entries: 2. No data was changed." {
		t.Fatalf("wallet audit command response=%q handled=%v err=%v", auditResponse, handled, err)
	}
	if otherGuild, err := db.HistoryPage(ctx, "623456789012345678", historyUser, "", 5); err != nil || len(otherGuild.Entries) != 0 {
		t.Fatalf("ledger leaked across guild: %+v err=%v", otherGuild, err)
	}
	if _, err := db.HistoryPage(ctx, "623456789012345678", historyUser, foreignCursor, 1); err == nil {
		t.Fatal("ledger cursor was accepted for another guild")
	}
	balanceName, balanceArgs, _ := commands.ParsePrefix("<@123> balance", "123")
	balanceCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "discord-message-101"})
	balanceResponse, handled, err := registry.Execute(balanceCtx, balanceName, balanceArgs)
	if err != nil || !handled || balanceResponse != "Your balance in this server is 625 Neko Coins." {
		t.Fatalf("balance command response=%q handled=%v err=%v", balanceResponse, handled, err)
	}
	profileResponse, handled, err := registry.Execute(balanceCtx, "profile", nil)
	if err != nil || !handled || profileResponse != "Your Neko Coins profile: 625 in your wallet and 0 in the guild bank. Daily streak: 1. XP: 0. Level: 1. Prestige: 0." {
		t.Fatalf("profile command response=%q handled=%v err=%v", profileResponse, handled, err)
	}
	if err := db.SetProfileTimezone(ctx, "guild-1", "user-1", "Europe/Berlin", "discord-timezone-101"); err != nil {
		t.Fatalf("save profile timezone through NekoDB: %v", err)
	}
	if err := db.SetProfileTimezone(ctx, "guild-1", "user-1", "Europe/Berlin", "discord-timezone-101"); err != nil {
		t.Fatalf("replay profile timezone through NekoDB: %v", err)
	}
	if err := db.SetProfileTimezone(ctx, "guild-1", "user-1", "Europe/Paris", "discord-timezone-101"); err == nil {
		t.Fatal("timezone write with a reused interaction ID and different value was accepted")
	}
	if zone, found, err := db.ProfileTimezone(ctx, "guild-1", "user-1"); err != nil || !found || zone != "Europe/Berlin" {
		t.Fatalf("read profile timezone=%q found=%v err=%v", zone, found, err)
	}
	if zone, found, err := db.ProfileTimezone(ctx, "guild-2", "user-1"); err != nil || found || zone != "" {
		t.Fatalf("timezone leaked across guild: zone=%q found=%v err=%v", zone, found, err)
	}
	if err := db.SetProfileBirthday(ctx, "guild-1", "user-1", "02-29", "discord-birthday-101"); err != nil {
		t.Fatalf("save profile birthday through NekoDB: %v", err)
	}
	if err := db.SetProfileBirthday(ctx, "guild-1", "user-1", "02-29", "discord-birthday-101"); err != nil {
		t.Fatalf("replay profile birthday through NekoDB: %v", err)
	}
	if err := db.SetProfileBirthday(ctx, "guild-1", "user-1", "03-01", "discord-birthday-101"); err == nil {
		t.Fatal("birthday write accepted a different date for a reused interaction ID")
	}
	if date, found, err := db.ProfileBirthday(ctx, "guild-1", "user-1"); err != nil || !found || date != "02-29" {
		t.Fatalf("read profile birthday=%q found=%v err=%v", date, found, err)
	}
	if date, found, err := db.ProfileBirthday(ctx, "guild-2", "user-1"); err != nil || found || date != "" {
		t.Fatalf("birthday leaked across guild: date=%q found=%v err=%v", date, found, err)
	}
	if err := db.ClearProfileBirthday(ctx, "guild-1", "user-1", "discord-birthday-clear-101"); err != nil {
		t.Fatalf("clear profile birthday through NekoDB: %v", err)
	}
	if date, found, err := db.ProfileBirthday(ctx, "guild-1", "user-1"); err != nil || found || date != "" {
		t.Fatalf("cleared profile birthday=%q found=%v err=%v", date, found, err)
	}
	birthdayCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "discord-birthday-command-101", PrivateResponse: true})
	birthdayResponse, handled, err := registry.Execute(birthdayCtx, "birthday", []string{"set", "11-05"})
	if err != nil || !handled || !strings.Contains(birthdayResponse, "saved privately") {
		t.Fatalf("mTLS birthday set command=%q handled=%v err=%v", birthdayResponse, handled, err)
	}
	birthdayReplay, handled, err := registry.Execute(birthdayCtx, "birthday", []string{"set", "11-05"})
	if err != nil || !handled || birthdayReplay != birthdayResponse {
		t.Fatalf("mTLS birthday command replay=%q handled=%v err=%v", birthdayReplay, handled, err)
	}
	birthdayConflict, handled, err := registry.Execute(birthdayCtx, "birthday", []string{"set", "11-06"})
	if err != nil || !handled || !strings.Contains(birthdayConflict, "couldn't confirm") {
		t.Fatalf("mTLS birthday idempotency conflict response=%q handled=%v err=%v", birthdayConflict, handled, err)
	}
	birthdayView, handled, err := registry.Execute(birthdayCtx, "birthday", []string{"view"})
	if err != nil || !handled || !strings.Contains(birthdayView, "11-05") {
		t.Fatalf("mTLS birthday view command=%q handled=%v err=%v", birthdayView, handled, err)
	}
	birthdayClearCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "discord-birthday-clear-command-101", PrivateResponse: true})
	birthdayClear, handled, err := registry.Execute(birthdayClearCtx, "birthday", []string{"clear"})
	if err != nil || !handled || !strings.Contains(birthdayClear, "removed") {
		t.Fatalf("mTLS birthday clear command=%q handled=%v err=%v", birthdayClear, handled, err)
	}
	xpEvent := commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "discord-xp-101"}
	xpTotal, xpLevel, xpDuplicate, err := db.Experience(ctx, xpEvent.GuildID, xpEvent.UserID, xpEvent.RequestID)
	if err != nil || xpTotal != 10 || xpLevel != 1 || xpDuplicate {
		t.Fatalf("award message XP total=%d level=%d duplicate=%v err=%v", xpTotal, xpLevel, xpDuplicate, err)
	}
	xpTotal, xpLevel, xpDuplicate, err = db.Experience(ctx, xpEvent.GuildID, xpEvent.UserID, xpEvent.RequestID)
	if err != nil || xpTotal != 10 || xpLevel != 1 || !xpDuplicate {
		t.Fatalf("replay message XP total=%d level=%d duplicate=%v err=%v", xpTotal, xpLevel, xpDuplicate, err)
	}
	if _, _, _, err := db.Experience(ctx, "guild-1", "user-1", "discord-xp-102"); !errors.Is(err, ErrRewardCooldown) {
		t.Fatalf("XP cooldown error=%v", err)
	}
	progressResponse, handled, err := registry.Execute(balanceCtx, "profile", nil)
	if err != nil || !handled || progressResponse != "Your Neko Coins profile: 625 in your wallet and 0 in the guild bank. Daily streak: 1. XP: 10. Level: 1. Prestige: 0." {
		t.Fatalf("profile progress response=%q handled=%v err=%v", progressResponse, handled, err)
	}
	shopResponse, handled, err := registry.Execute(balanceCtx, "shop", nil)
	if err != nil || !handled || !strings.Contains(shopResponse, "page 1/1") || !strings.Contains(shopResponse, "Royal Tea Cup") ||
		!strings.Contains(shopResponse, "2 left") || !strings.Contains(shopResponse, "Storybook") ||
		!strings.Contains(shopResponse, "Preview: <https://cdn.example.test/items/storybook.png>") {
		t.Fatalf("shop catalog response=%q handled=%v err=%v", shopResponse, handled, err)
	}
	catalogBefore, err := db.Catalog(ctx, "guild-1", "user-1", "catalog-before-buy")
	if err != nil || len(catalogBefore) != 4 || catalogBefore[0].ID != "dynamic-cup" || catalogBefore[0].Price != 10 ||
		catalogBefore[1].ID != "storybook" || catalogBefore[1].PreviewURL != "https://cdn.example.test/items/storybook.png" ||
		catalogBefore[2].ID != "tea-cup" || catalogBefore[2].StockLimit != 2 ||
		catalogBefore[2].RemainingStock != 2 || catalogBefore[3].Category != "nails" || catalogBefore[3].NailDesign == nil ||
		catalogBefore[3].NailDesign.Design != "Ribbon shimmer" || len(catalogBefore[3].NailDesign.Colors) != 2 {
		t.Fatalf("limited catalog before purchase=%+v err=%v", catalogBefore, err)
	}
	dynamicGuild, dynamicUser := "dynamic-guild", "dynamic-user"
	dynamicDailyCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: dynamicGuild, UserID: dynamicUser, RequestID: "dynamic-daily"})
	if response, handled, err := registry.Execute(dynamicDailyCtx, "daily", nil); err != nil || !handled || !strings.Contains(response, "100") {
		t.Fatalf("fund dynamic catalog test wallet response=%q handled=%v err=%v", response, handled, err)
	}
	dynamicCatalog, err := db.Catalog(ctx, dynamicGuild, dynamicUser, "dynamic-catalog-before")
	if err != nil || dynamicCatalog[0].Price != 10 {
		t.Fatalf("dynamic catalog before purchase=%+v err=%v", dynamicCatalog, err)
	}
	dynamicBuyCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: dynamicGuild, UserID: dynamicUser, RequestID: "dynamic-purchase-1"})
	dynamicBuy, handled, err := registry.Execute(dynamicBuyCtx, "buy", []string{"dynamic-cup"})
	if err != nil || !handled || !strings.Contains(dynamicBuy, "for 10 Neko Coins") {
		t.Fatalf("dynamic purchase response=%q handled=%v err=%v", dynamicBuy, handled, err)
	}
	dynamicCatalog, err = db.Catalog(ctx, dynamicGuild, dynamicUser, "dynamic-catalog-after")
	if err != nil || dynamicCatalog[0].Price != 12 {
		t.Fatalf("dynamic catalog after purchase=%+v err=%v", dynamicCatalog, err)
	}
	dynamicShopCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: dynamicGuild, UserID: dynamicUser, RequestID: "dynamic-shop-after"})
	dynamicShop, handled, err := registry.Execute(dynamicShopCtx, "shop", nil)
	if err != nil || !handled || !strings.Contains(dynamicShop, "Dynamic Tea Cup") || !strings.Contains(dynamicShop, "12 Neko Coins") {
		t.Fatalf("dynamic price display response=%q handled=%v err=%v", dynamicShop, handled, err)
	}
	dynamicReplay, handled, err := registry.Execute(dynamicBuyCtx, "buy", []string{"dynamic-cup"})
	if err != nil || !handled || !strings.Contains(dynamicReplay, "already recorded") || !strings.Contains(dynamicReplay, "balance is 90") {
		t.Fatalf("dynamic purchase replay response=%q handled=%v err=%v", dynamicReplay, handled, err)
	}
	dynamicName, dynamicPrice, dynamicBalance, dynamicQuantity, dynamicDuplicate, err := db.Purchase(ctx, dynamicGuild, dynamicUser,
		"dynamic-cup", "dynamic-purchase-1")
	if err != nil || dynamicName != "Dynamic Tea Cup" || dynamicPrice != 10 || dynamicBalance != 90 || dynamicQuantity != 1 || !dynamicDuplicate {
		t.Fatalf("dynamic purchase receipt name=%q price=%d balance=%d quantity=%d duplicate=%v err=%v",
			dynamicName, dynamicPrice, dynamicBalance, dynamicQuantity, dynamicDuplicate, err)
	}
	activeCollection, err := db.CurrentCollection(ctx, "123456789012345678", "123456789012345679")
	if err != nil || activeCollection.CollectionID != "always" || activeCollection.GuildID != "123456789012345678" ||
		activeCollection.TimeZone != "Europe/Berlin" || activeCollection.LocalDate == "" {
		t.Fatalf("current NekoDB collection=%+v err=%v", activeCollection, err)
	}
	otherGuildCollection, err := db.CurrentCollection(ctx, "223456789012345678", "123456789012345679")
	if err != nil || otherGuildCollection.CollectionID != "west-coast" || otherGuildCollection.TimeZone != "America/Los_Angeles" {
		t.Fatalf("guild-specific NekoDB collection=%+v err=%v", otherGuildCollection, err)
	}
	hasActiveNails, err := db.HasActiveNailCollection(ctx, "323456789012345678", "123456789012345679", "everyday")
	if err != nil || !hasActiveNails {
		t.Fatalf("active Nail Studio collection=%v err=%v", hasActiveNails, err)
	}
	hasInactiveNails, err := db.HasActiveNailCollection(ctx, "123456789012345678", "123456789012345679", "always")
	if err != nil || hasInactiveNails {
		t.Fatalf("non-matching Nail Studio collection=%v err=%v", hasInactiveNails, err)
	}
	collectionDefinition, ok := registry.Definition("collection")
	if !ok || !collectionDefinition.Ephemeral {
		t.Fatalf("collection slash definition=%+v present=%v", collectionDefinition, ok)
	}
	collectionCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "123456789012345678", UserID: "123456789012345679"})
	collectionResponse, handled, err := registry.Execute(collectionCtx, "collection", nil)
	if err != nil || !handled || !strings.Contains(collectionResponse, "Royal Season") ||
		!strings.Contains(collectionResponse, activeCollection.TimeZone) {
		t.Fatalf("collection command response=%q handled=%v err=%v", collectionResponse, handled, err)
	}
	nailCatalogResponse, handled, err := registry.Execute(balanceCtx, "nail-catalog", nil)
	if err != nil || !handled || !strings.Contains(nailCatalogResponse, "Ribbon Nails") ||
		!strings.Contains(nailCatalogResponse, "#B7D6F2/#F3E8FF · short length · almond · Ribbon shimmer · pearl · rare") ||
		!strings.Contains(nailCatalogResponse, "Season: winter") {
		t.Fatalf("NekoDB-backed nail catalog response=%q handled=%v err=%v", nailCatalogResponse, handled, err)
	}
	nailSetCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "nail-set-not-owned"})
	nailSetResponse, handled, err := registry.Execute(nailSetCtx, "nail-set", []string{"zz-nails"})
	if err != nil || !handled || nailSetResponse != "You need to own that nail design in this server before wearing it." {
		t.Fatalf("unowned nail command response=%q handled=%v err=%v", nailSetResponse, handled, err)
	}
	shopName, shopArgs, matched := commands.ParsePrefix("nya!shop 1", "123")
	if !matched || shopName != "shop" || len(shopArgs) != 1 || shopArgs[0] != "1" {
		t.Fatalf("shop prefix parse name=%q args=%v matched=%v", shopName, shopArgs, matched)
	}
	shopPageResponse, handled, err := registry.Execute(balanceCtx, shopName, shopArgs)
	if err != nil || !handled || !strings.Contains(shopPageResponse, "Royal Tea Cup") {
		t.Fatalf("shop page response=%q handled=%v err=%v", shopPageResponse, handled, err)
	}
	buyName, buyArgs, matched := commands.ParsePrefix("nya!buy tea-cup", "123")
	if !matched || buyName != "buy" {
		t.Fatalf("buy prefix parse name=%q args=%v matched=%v", buyName, buyArgs, matched)
	}
	buyCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "111111111111111111"})
	buyResponse, handled, err := registry.Execute(buyCtx, buyName, buyArgs)
	if err != nil || !handled || buyResponse != "Purchased Royal Tea Cup for 35 Neko Coins. Reference: `111111111111111111`. Your balance is 590, and you now own 1." {
		t.Fatalf("buy command response=%q handled=%v err=%v", buyResponse, handled, err)
	}
	catalogAfterFirst, err := db.Catalog(ctx, "guild-1", "user-1", "catalog-after-first-buy")
	if err != nil || catalogAfterFirst[2].RemainingStock != 1 {
		t.Fatalf("limited catalog after first purchase=%+v err=%v", catalogAfterFirst, err)
	}
	replayedBuy, handled, err := registry.Execute(buyCtx, buyName, buyArgs)
	if err != nil || !handled || replayedBuy != "That purchase was already recorded: Royal Tea Cup. Reference: `111111111111111111`. Your balance is 590 Neko Coins." {
		t.Fatalf("buy replay response=%q handled=%v err=%v", replayedBuy, handled, err)
	}
	wardrobeCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "wardrobe-equip-101"})
	equipResponse, handled, err := registry.Execute(wardrobeCtx, "equip", []string{"accessory", "tea-cup"})
	if err != nil || !handled || equipResponse != "Your **accessory** slot now features **Royal Tea Cup**. Lovely choice." {
		t.Fatalf("equip response=%q handled=%v err=%v", equipResponse, handled, err)
	}
	blockedRefundCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "discord-refund-equipped"})
	blockedRefund, handled, err := registry.Execute(blockedRefundCtx, "refund", []string{"111111111111111111"})
	if err != nil || !handled || blockedRefund != "Unequip your last copy of that item before requesting a refund." {
		t.Fatalf("equipped refund response=%q handled=%v err=%v", blockedRefund, handled, err)
	}
	replayedEquip, handled, err := registry.Execute(wardrobeCtx, "equip", []string{"accessory", "tea-cup"})
	if err != nil || !handled || replayedEquip != "That wardrobe change was already recorded: **Royal Tea Cup** is in your **accessory** slot." {
		t.Fatalf("equip replay response=%q handled=%v err=%v", replayedEquip, handled, err)
	}
	wardrobeResponse, handled, err := registry.Execute(balanceCtx, "wardrobe", nil)
	if err != nil || !handled || wardrobeResponse != "Your Neko Boutique wardrobe:\n**accessory** — `Royal Tea Cup` (`tea-cup`)" {
		t.Fatalf("wardrobe response=%q handled=%v err=%v", wardrobeResponse, handled, err)
	}
	saveOutfitCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "outfit-save-101"})
	savedOutfit, handled, err := registry.Execute(saveOutfitCtx, "outfit-save", []string{"tea-time"})
	if err != nil || !handled || savedOutfit != "Saved your current look as **tea-time**." {
		t.Fatalf("outfit save response=%q handled=%v err=%v", savedOutfit, handled, err)
	}
	outfitList, handled, err := registry.Execute(balanceCtx, "outfit-list", nil)
	if err != nil || !handled || outfitList != "Your saved Neko Boutique outfits:\n• **tea-time** — 1 pieces" {
		t.Fatalf("outfit list response=%q handled=%v err=%v", outfitList, handled, err)
	}
	otherGuildOutfitsCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-2", UserID: "user-1"})
	otherGuildOutfits, handled, err := registry.Execute(otherGuildOutfitsCtx, "outfit-list", nil)
	if err != nil || !handled || otherGuildOutfits != "You haven't saved an outfit yet. Save your current look with **outfit-save**." {
		t.Fatalf("other-guild outfit list response=%q handled=%v err=%v", otherGuildOutfits, handled, err)
	}
	unequipCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "wardrobe-clear-101"})
	unequipResponse, handled, err := registry.Execute(unequipCtx, "unequip", []string{"accessory"})
	if err != nil || !handled || unequipResponse != "Your **accessory** slot is clear and ready for another look." {
		t.Fatalf("unequip response=%q handled=%v err=%v", unequipResponse, handled, err)
	}
	applyOutfitCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "outfit-apply-101"})
	applyOutfit, handled, err := registry.Execute(applyOutfitCtx, "outfit", []string{"tea-time"})
	if err != nil || !handled || applyOutfit != "Applied **tea-time** with 1 wardrobe piece." {
		t.Fatalf("outfit apply response=%q handled=%v err=%v", applyOutfit, handled, err)
	}
	replayedOutfit, handled, err := registry.Execute(applyOutfitCtx, "outfit", []string{"tea-time"})
	if err != nil || !handled || replayedOutfit != "That **tea-time** outfit was already applied." {
		t.Fatalf("outfit replay response=%q handled=%v err=%v", replayedOutfit, handled, err)
	}
	deleteOutfitCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "outfit-delete-101"})
	deletedOutfit, handled, err := registry.Execute(deleteOutfitCtx, "outfit-delete", []string{"tea-time"})
	if err != nil || !handled || deletedOutfit != "Removed the saved **tea-time** outfit." {
		t.Fatalf("outfit delete response=%q handled=%v err=%v", deletedOutfit, handled, err)
	}
	missingOutfitCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "outfit-missing-101"})
	missingOutfit, handled, err := registry.Execute(missingOutfitCtx, "outfit", []string{"tea-time"})
	if err != nil || !handled || missingOutfit != "I couldn't find that saved outfit in this server." {
		t.Fatalf("missing outfit response=%q handled=%v err=%v", missingOutfit, handled, err)
	}
	noOwnershipCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "no-wallet", RequestID: "wardrobe-not-owned"})
	notOwnedResponse, handled, err := registry.Execute(noOwnershipCtx, "equip", []string{"accessory", "tea-cup"})
	if err != nil || !handled || notOwnedResponse != "You need to own that boutique piece in this server before wearing it." {
		t.Fatalf("unowned equip response=%q handled=%v err=%v", notOwnedResponse, handled, err)
	}
	poorBuyCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "no-wallet", RequestID: "discord-buy-no-funds"})
	poorBuy, handled, err := registry.Execute(poorBuyCtx, "buy", []string{"tea-cup"})
	if err != nil || !handled || poorBuy != "Your wallet does not have enough Neko Coins for that item." {
		t.Fatalf("insufficient-funds purchase response=%q handled=%v err=%v", poorBuy, handled, err)
	}
	mentionBuyName, mentionBuyArgs, matched := commands.ParsePrefix("<@123> buy tea-cup", "123")
	if !matched || mentionBuyName != "buy" {
		t.Fatalf("buy mention parse name=%q args=%v matched=%v", mentionBuyName, mentionBuyArgs, matched)
	}
	mentionBuyCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "222222222222222222"})
	mentionBuy, handled, err := registry.Execute(mentionBuyCtx, mentionBuyName, mentionBuyArgs)
	if err != nil || !handled || mentionBuy != "Purchased Royal Tea Cup for 35 Neko Coins. Reference: `222222222222222222`. Your balance is 555, and you now own 2." {
		t.Fatalf("mention purchase response=%q handled=%v err=%v", mentionBuy, handled, err)
	}
	thirdBuyerCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "third-buyer", RequestID: "daily-third-buyer"})
	if _, handled, err := registry.Execute(thirdBuyerCtx, "daily", nil); err != nil || !handled {
		t.Fatalf("fund synthetic third buyer: handled=%v err=%v", handled, err)
	}
	soldOutCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "third-buyer", RequestID: "333333333333333333"})
	soldOutResponse, handled, err := registry.Execute(soldOutCtx, "buy", []string{"tea-cup"})
	if err != nil || !handled || soldOutResponse != "That limited boutique piece has sold out in this server." {
		t.Fatalf("sold-out purchase response=%q handled=%v err=%v", soldOutResponse, handled, err)
	}
	refundCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "discord-refund-101"})
	refundResponse, handled, err := registry.Execute(refundCtx, "refund", []string{"111111111111111111"})
	if err != nil || !handled || refundResponse != "Refunded Royal Tea Cup for 35 Neko Coins. Your balance is now 590." {
		t.Fatalf("refund response=%q handled=%v err=%v", refundResponse, handled, err)
	}
	catalogAfterRefund, err := db.Catalog(ctx, "guild-1", "user-1", "catalog-after-refund")
	if err != nil || catalogAfterRefund[2].RemainingStock != 1 {
		t.Fatalf("limited catalog after refund=%+v err=%v", catalogAfterRefund, err)
	}
	refundReplay, handled, err := registry.Execute(refundCtx, "refund", []string{"111111111111111111"})
	if err != nil || !handled || refundReplay != "That refund is already recorded for Royal Tea Cup. Your balance is 590 Neko Coins." {
		t.Fatalf("refund replay response=%q handled=%v err=%v", refundReplay, handled, err)
	}
	otherRefundCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "discord-refund-102"})
	secondRefund, handled, err := registry.Execute(otherRefundCtx, "refund", []string{"111111111111111111"})
	if err != nil || !handled || secondRefund != "That purchase has already been refunded." {
		t.Fatalf("second refund response=%q handled=%v err=%v", secondRefund, handled, err)
	}
	inventoryResponse, handled, err := registry.Execute(balanceCtx, "inventory", nil)
	if err != nil || !handled || inventoryResponse != "Your Neko Coins inventory:\n`tea-cup` × 1" {
		t.Fatalf("inventory response=%q handled=%v err=%v", inventoryResponse, handled, err)
	}
	cooldownCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-1", UserID: "user-1", RequestID: "discord-message-102"})
	cooldownResponse, handled, err := registry.Execute(cooldownCtx, dailyName, dailyArgs)
	if err != nil || !handled || cooldownResponse != "Your daily reward is not ready yet. Please come back after the cooldown." {
		t.Fatalf("cooldown response=%q handled=%v err=%v", cooldownResponse, handled, err)
	}

	otherGuildCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "guild-2", UserID: "user-1", RequestID: "discord-message-100"})
	otherGuildResponse, handled, err := registry.Execute(otherGuildCtx, dailyName, dailyArgs)
	if err != nil || !handled || otherGuildResponse != persona.DailyReward("discord-message-100", 100, 100, 1) {
		t.Fatalf("other guild economy response=%q handled=%v err=%v", otherGuildResponse, handled, err)
	}

	caseRecord, caseDuplicate, err := db.RecordModerationCase(ctx, "111111111111111111", "333333333333333333", "444444444444444444",
		"timeout", "Repeated spam", time.Minute, "discord-interaction-case-1")
	if err != nil || caseDuplicate || caseRecord.Number != 1 || caseRecord.GuildID != "111111111111111111" {
		t.Fatalf("moderation case=%+v duplicate=%v err=%v", caseRecord, caseDuplicate, err)
	}
	loadedCase, err := db.ModerationCase(ctx, "111111111111111111", caseRecord.Number)
	if err != nil || loadedCase != caseRecord {
		t.Fatalf("exact moderation case=%+v expected=%+v err=%v", loadedCase, caseRecord, err)
	}
	if _, err := db.ModerationCase(ctx, "222222222222222222", caseRecord.Number); err == nil {
		t.Fatal("exact moderation case lookup crossed guild boundaries")
	}
	replayedCase, caseDuplicate, err := db.RecordModerationCase(ctx, "111111111111111111", "333333333333333333", "444444444444444444",
		"timeout", "Repeated spam", time.Minute, "discord-interaction-case-1")
	if err != nil || !caseDuplicate || replayedCase != caseRecord {
		t.Fatalf("moderation replay=%+v duplicate=%v err=%v", replayedCase, caseDuplicate, err)
	}
	intent, caseDuplicate, err := db.BeginModerationCase(ctx, "111111111111111111", "333333333333333333", "555555555555555555",
		"kick", "Repeated spam", 0, "discord-interaction-intent-1")
	if err != nil || caseDuplicate || intent.Status != nekodbv1.ModerationCaseStatusPending || intent.Number != 2 {
		t.Fatalf("moderation intent=%+v duplicate=%v err=%v", intent, caseDuplicate, err)
	}
	intentReplay, caseDuplicate, err := db.BeginModerationCase(ctx, "111111111111111111", "333333333333333333", "555555555555555555",
		"kick", "Repeated spam", 0, "discord-interaction-intent-1")
	if err != nil || !caseDuplicate || intentReplay != intent {
		t.Fatalf("moderation intent replay=%+v duplicate=%v err=%v", intentReplay, caseDuplicate, err)
	}
	completedIntent, caseDuplicate, err := db.CompleteModerationCase(ctx, "111111111111111111", "333333333333333333",
		"discord-interaction-intent-1", "succeeded")
	if err != nil || caseDuplicate || completedIntent.Status != nekodbv1.ModerationCaseStatusSucceeded || completedIntent.CompletedAt.IsZero() {
		t.Fatalf("completed moderation intent=%+v duplicate=%v err=%v", completedIntent, caseDuplicate, err)
	}
	completionReplay, caseDuplicate, err := db.CompleteModerationCase(ctx, "111111111111111111", "333333333333333333",
		"discord-interaction-intent-1", "succeeded")
	if err != nil || !caseDuplicate || completionReplay != completedIntent {
		t.Fatalf("moderation completion replay=%+v duplicate=%v err=%v", completionReplay, caseDuplicate, err)
	}
	if _, _, err := db.CompleteModerationCase(ctx, "111111111111111111", "666666666666666666", "discord-interaction-intent-1", "succeeded"); !isRemoteCode(err, "INVALID_TRANSITION") {
		t.Fatalf("different actor completed case: %v", err)
	}
	if _, _, err := db.CompleteModerationCase(ctx, "111111111111111111", "333333333333333333", "discord-interaction-intent-1", "failed"); !isRemoteCode(err, "INVALID_TRANSITION") {
		t.Fatalf("changed outcome completed case: %v", err)
	}
	unknownIntent, caseDuplicate, err := db.BeginModerationCase(ctx, "111111111111111111", "333333333333333333", "666666666666666666",
		"kick", "Uncertain Discord response", 0, "discord-interaction-intent-unknown")
	if err != nil || caseDuplicate || unknownIntent.Number != 3 || unknownIntent.Status != nekodbv1.ModerationCaseStatusPending {
		t.Fatalf("unknown moderation intent=%+v duplicate=%v err=%v", unknownIntent, caseDuplicate, err)
	}
	unknownIntent, caseDuplicate, err = db.CompleteModerationCase(ctx, "111111111111111111", "333333333333333333",
		"discord-interaction-intent-unknown", "unknown")
	if err != nil || caseDuplicate || unknownIntent.Status != nekodbv1.ModerationCaseStatusUnknown {
		t.Fatalf("unknown moderation completion=%+v duplicate=%v err=%v", unknownIntent, caseDuplicate, err)
	}
	resolvedIntent, caseDuplicate, err := db.ResolveModerationCase(ctx, "111111111111111111", "444444444444444444",
		unknownIntent.Number, "succeeded", "Verified Discord audit entry", "discord-case-review-1")
	if err != nil || caseDuplicate || resolvedIntent.Status != nekodbv1.ModerationCaseStatusUnknown ||
		resolvedIntent.ResolutionOutcome != "succeeded" || resolvedIntent.ResolvedBy != "444444444444444444" ||
		resolvedIntent.ResolutionNote != "Verified Discord audit entry" || resolvedIntent.ResolvedAt.IsZero() {
		t.Fatalf("moderation review=%+v duplicate=%v err=%v", resolvedIntent, caseDuplicate, err)
	}
	reviewReplay, caseDuplicate, err := db.ResolveModerationCase(ctx, "111111111111111111", "444444444444444444",
		unknownIntent.Number, "succeeded", "Verified Discord audit entry", "discord-case-review-1")
	if err != nil || !caseDuplicate || reviewReplay != resolvedIntent {
		t.Fatalf("moderation review replay=%+v duplicate=%v err=%v", reviewReplay, caseDuplicate, err)
	}
	if _, _, err := db.ResolveModerationCase(ctx, "111111111111111111", "555555555555555555",
		unknownIntent.Number, "failed", "Conflicting review", "discord-case-review-2"); !isRemoteCode(err, "INVALID_TRANSITION") {
		t.Fatalf("conflicting review changed an existing resolution: %v", err)
	}
	pendingIntent, caseDuplicate, err := db.BeginModerationCase(ctx, "111111111111111111", "333333333333333333", "888888888888888888",
		"ban", "The response was not recorded", 0, "discord-interaction-intent-pending-review")
	if err != nil || caseDuplicate || pendingIntent.Number != 4 || pendingIntent.Status != nekodbv1.ModerationCaseStatusPending {
		t.Fatalf("pending review intent=%+v duplicate=%v err=%v", pendingIntent, caseDuplicate, err)
	}
	pendingReview, caseDuplicate, err := db.ResolveModerationCase(ctx, "111111111111111111", "555555555555555555",
		pendingIntent.Number, "failed", "Discord request was not issued", "discord-case-review-pending")
	if err != nil || caseDuplicate || pendingReview.Status != nekodbv1.ModerationCaseStatusPending ||
		!pendingReview.CompletedAt.IsZero() || pendingReview.ResolutionOutcome != "failed" || pendingReview.ResolvedAt.IsZero() {
		t.Fatalf("pending case review=%+v duplicate=%v err=%v", pendingReview, caseDuplicate, err)
	}
	changedCase, _, caseDuplicateErr := db.RecordModerationCase(ctx, "111111111111111111", "333333333333333333", "444444444444444444",
		"timeout", "Changed reason", time.Minute, "discord-interaction-case-1")
	if caseDuplicateErr == nil || !isRemoteCode(caseDuplicateErr, "IDEMPOTENCY_CONFLICT") {
		t.Fatalf("changed moderation request result=%+v err=%v", changedCase, caseDuplicateErr)
	}
	otherGuildCase, caseDuplicate, err := db.RecordModerationCase(ctx, "222222222222222222", "333333333333333333", "444444444444444444",
		"warn", "Repeated spam", 0, "discord-interaction-case-1")
	if err != nil || caseDuplicate || otherGuildCase.GuildID != "222222222222222222" || otherGuildCase.Number != 1 {
		t.Fatalf("other-guild moderation case=%+v duplicate=%v err=%v", otherGuildCase, caseDuplicate, err)
	}
	caseHistory, err := db.ModerationHistory(ctx, "111111111111111111", 5)
	if err != nil || len(caseHistory) != 4 || caseHistory[0].Number != 4 || caseHistory[0].ResolutionOutcome != "failed" ||
		caseHistory[0].Status != nekodbv1.ModerationCaseStatusPending || caseHistory[1].Number != 3 ||
		caseHistory[1].ResolutionOutcome != "succeeded" || caseHistory[2].Number != 2 || caseHistory[3].Number != 1 {
		t.Fatalf("guild-1 moderation history=%+v err=%v", caseHistory, err)
	}
	commandIntent, caseDuplicate, err := db.BeginModerationCase(ctx, "111111111111111111", "333333333333333333", "777777777777777777",
		"timeout", "Unknown gateway result", time.Minute, "discord-interaction-command-review")
	if err != nil || caseDuplicate || commandIntent.Number != 5 {
		t.Fatalf("command review intent=%+v duplicate=%v err=%v", commandIntent, caseDuplicate, err)
	}
	commandIntent, caseDuplicate, err = db.CompleteModerationCase(ctx, "111111111111111111", "333333333333333333",
		"discord-interaction-command-review", "unknown")
	if err != nil || caseDuplicate || commandIntent.Status != nekodbv1.ModerationCaseStatusUnknown {
		t.Fatalf("command review unknown outcome=%+v duplicate=%v err=%v", commandIntent, caseDuplicate, err)
	}
	otherGuildHistory, err := db.ModerationHistory(ctx, "222222222222222222", 5)
	if err != nil || len(otherGuildHistory) != 1 || otherGuildHistory[0].GuildID != "222222222222222222" || otherGuildHistory[0].Number != 1 {
		t.Fatalf("guild-2 moderation history=%+v err=%v", otherGuildHistory, err)
	}
	historyService, err := moderation.NewService(db, &moderationIntegrationStub{})
	if err != nil {
		t.Fatal(err)
	}
	historyRegistry := commands.NewRegistry()
	if err := historyRegistry.RegisterModerationCommands(historyService); err != nil {
		t.Fatal(err)
	}
	privateHistoryCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "111111111111111111",
		UserID: "333333333333333333", PrivateResponse: true})
	historyReply, handled, err := historyRegistry.Execute(privateHistoryCtx, "cases", []string{"4"})
	if err != nil || !handled || !strings.Contains(historyReply, "#5") || !strings.Contains(historyReply, "#4") ||
		!strings.Contains(historyReply, "reviewed succeeded") {
		t.Fatalf("end-to-end case history response=%q handled=%v err=%v", historyReply, handled, err)
	}
	publicHistoryCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "111111111111111111",
		UserID: "333333333333333333"})
	publicHistoryReply, handled, err := historyRegistry.Execute(publicHistoryCtx, "cases", []string{"4"})
	if err != nil || !handled || strings.Contains(publicHistoryReply, "#5") || !strings.Contains(publicHistoryReply, "private slash") {
		t.Fatalf("public case history response=%q handled=%v err=%v", publicHistoryReply, handled, err)
	}
	privateReviewCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "111111111111111111",
		UserID: "444444444444444444", RequestID: "discord-review-interaction-1", PrivateResponse: true})
	reviewReply, handled, err := historyRegistry.Execute(privateReviewCtx, "case-resolve", []string{
		"5", "succeeded", "Verified", "Discord", "audit", "entry"})
	if err != nil || !handled || !strings.Contains(reviewReply, "Original case status remains unknown") ||
		!strings.Contains(reviewReply, "no Discord action was repeated") || strings.Contains(reviewReply, "@everyone") {
		t.Fatalf("end-to-end case review response=%q handled=%v err=%v", reviewReply, handled, err)
	}
	publicReviewCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "111111111111111111",
		UserID: "444444444444444444", RequestID: "discord-review-public-1"})
	publicReviewReply, handled, err := historyRegistry.Execute(publicReviewCtx, "case-resolve", []string{
		"5", "failed", "Do not expose this"})
	if err != nil || !handled || !strings.Contains(publicReviewReply, "private slash") {
		t.Fatalf("public case review response=%q handled=%v err=%v", publicReviewReply, handled, err)
	}

	bankSeed := commands.WithInvocation(ctx, commands.Invocation{GuildID: "bank-guild", UserID: "bank-user", RequestID: "bank-daily-seed"})
	if _, handled, err := registry.Execute(bankSeed, "daily", nil); err != nil || !handled {
		t.Fatalf("seed bank wallet handled=%v err=%v", handled, err)
	}
	depositName, depositArgs, matched := commands.ParsePrefix("nya!deposit 40", "123")
	if !matched || depositName != "deposit" {
		t.Fatalf("deposit prefix parse name=%q args=%v matched=%v", depositName, depositArgs, matched)
	}
	depositCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "bank-guild", UserID: "bank-user", RequestID: "discord-bank-deposit-1"})
	depositResponse, handled, err := registry.Execute(depositCtx, depositName, depositArgs)
	if err != nil || !handled || depositResponse != "Deposit complete: 40 Neko Coins. Your wallet has 60 and your bank has 40." {
		t.Fatalf("bank deposit response=%q handled=%v err=%v", depositResponse, handled, err)
	}
	depositReplay, handled, err := registry.Execute(depositCtx, depositName, depositArgs)
	if err != nil || !handled || !strings.Contains(depositReplay, "already recorded") {
		t.Fatalf("bank deposit replay=%q handled=%v err=%v", depositReplay, handled, err)
	}
	withdrawCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "bank-guild", UserID: "bank-user", RequestID: "discord-bank-withdraw-1"})
	withdrawResponse, handled, err := registry.Execute(withdrawCtx, "withdraw", []string{"15"})
	if err != nil || !handled || withdrawResponse != "Withdraw complete: 15 Neko Coins. Your wallet has 75 and your bank has 25." {
		t.Fatalf("bank withdrawal response=%q handled=%v err=%v", withdrawResponse, handled, err)
	}
	bankWallet, bankBalance, _, _, _, err := db.BankProgress(ctx, "bank-guild", "bank-user")
	if err != nil || bankWallet != 75 || bankBalance != 25 {
		t.Fatalf("restored bank profile wallet=%d bank=%d err=%v", bankWallet, bankBalance, err)
	}
	otherBankWallet, otherBankBalance, _, _, _, err := db.BankProgress(ctx, "other-bank-guild", "bank-user")
	if err != nil || otherBankWallet != 0 || otherBankBalance != 0 {
		t.Fatalf("bank data crossed guild boundary wallet=%d bank=%d err=%v", otherBankWallet, otherBankBalance, err)
	}

	moderationDiscord := &moderationIntegrationStub{}
	moderationService, err := moderation.NewService(db, moderationDiscord)
	if err != nil {
		t.Fatal(err)
	}
	if err := registry.RegisterModerationCommands(moderationService); err != nil {
		t.Fatal(err)
	}
	moderationCtx := commands.WithInvocation(ctx, commands.Invocation{GuildID: "100", UserID: "200", RequestID: "300"})
	moderationResponse, handled, err := registry.Execute(moderationCtx, "kick", []string{"400", "Repeated", "spam"})
	if err != nil || !handled || !strings.Contains(moderationResponse, "completed and recorded") || len(moderationDiscord.actions) != 1 {
		t.Fatalf("moderation end-to-end response=%q handled=%v actions=%d err=%v", moderationResponse, handled, len(moderationDiscord.actions), err)
	}
	moderationReplay, handled, err := registry.Execute(moderationCtx, "kick", []string{"400", "Repeated", "spam"})
	if err != nil || !handled || !strings.Contains(moderationReplay, "already recorded") || len(moderationDiscord.actions) != 1 {
		t.Fatalf("moderation replay=%q handled=%v actions=%d err=%v", moderationReplay, handled, len(moderationDiscord.actions), err)
	}

	forbidden, err := New(config.Config{
		DatabaseURL: endpoint, DatabaseAddress: parsed.Host, DatabaseName: "nekodb.test",
		DatabaseNamespace: "other-app", DatabaseCA: caPath, ClientCert: clientCertPath,
		ClientKey: clientKeyPath, DatabaseTimeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := forbidden.Get(ctx, "profile/user-1"); !isRemoteCode(err, "FORBIDDEN") {
		t.Fatalf("ungranted namespace error=%v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Health(ctx); err != nil {
		t.Fatalf("transport health failed after store close: %v", err)
	}
	if err := db.Ready(ctx); err == nil {
		t.Fatal("readiness succeeded after the store was closed")
	}
	unreadyResponse, unreadyHandled, unreadyErr := registry.Execute(ctx, "db-health", nil)
	if unreadyErr != nil || !unreadyHandled || unreadyResponse != "NekoDB is unavailable or not ready right now." {
		t.Fatalf("unready database command response=%q handled=%v err=%v", unreadyResponse, unreadyHandled, unreadyErr)
	}
}

func TestReadinessRequiresConsistentStorageLimits(t *testing.T) {
	valid := nekodbv1.StorageStats{Sequence: 3, LiveKeys: 2, Receipts: 1, WALBytes: 128,
		MaxLiveKeys: 10, MaxReceipts: 10, MaxWALBytes: 1024, Ready: true}
	if !validReadinessStats(valid) {
		t.Fatal("consistent readiness stats were rejected")
	}
	tests := []nekodbv1.StorageStats{
		{},
		{Ready: true, MaxLiveKeys: 10, MaxReceipts: 10, MaxWALBytes: 1024, LiveKeys: -1},
		{Ready: true, MaxLiveKeys: 10, MaxReceipts: 10, MaxWALBytes: 1024, LiveKeys: 11},
		{Ready: true, MaxLiveKeys: 10, MaxReceipts: 10, MaxWALBytes: 1024, Receipts: 11},
		{Ready: true, MaxLiveKeys: 10, MaxReceipts: 10, MaxWALBytes: 1024, WALBytes: 1025},
		{Ready: true, MaxLiveKeys: 0, MaxReceipts: 10, MaxWALBytes: 1024},
	}
	for i, stats := range tests {
		if validReadinessStats(stats) {
			t.Errorf("invalid readiness stats case %d was accepted: %+v", i, stats)
		}
	}
}

func TestCatalogTextIsSafeForDiscordOutput(t *testing.T) {
	for _, itemID := range []string{"tea-cup", "a_1"} {
		if !validCatalogID(itemID) {
			t.Errorf("valid catalog ID rejected: %q", itemID)
		}
	}
	for _, itemID := range []string{"", "@everyone", "TeaCup", "a/1", strings.Repeat("a", 33)} {
		if validCatalogID(itemID) {
			t.Errorf("unsafe catalog ID accepted: %q", itemID)
		}
	}
	for _, label := range []string{"Royal Tea Cup", "Story-book!"} {
		if !validCatalogLabel(label) {
			t.Errorf("valid catalog label rejected: %q", label)
		}
	}
	for _, label := range []string{"@everyone", "<@123>", "Tea\nCup", strings.Repeat("a", 65)} {
		if validCatalogLabel(label) {
			t.Errorf("unsafe catalog label accepted: %q", label)
		}
	}
}

func TestNekoDBClientVerifiesConfiguredServerIdentity(t *testing.T) {
	root := t.TempDir()
	caCert, caKey, caPEM := makeTestCA(t)
	caPath := filepath.Join(root, "ca.pem")
	writeTestFile(t, caPath, caPEM)
	clientCertPath, clientKeyPath := issueTestCertificate(t, root, caCert, caKey, "client", "", "nekotori")
	serverCertPath, serverKeyPath := issueTestCertificate(t, root, caCert, caKey, "server", "nekodb.test", "")
	serverCertificate, err := tls.LoadX509KeyPair(serverCertPath, serverKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tlsListener := tls.NewListener(listener, &tls.Config{MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13,
		Certificates: []tls.Certificate{serverCertificate}, NextProtos: []string{"nekodb/1"}})
	defer tlsListener.Close()
	go func() {
		conn, err := tlsListener.Accept()
		if err == nil {
			defer conn.Close()
			_ = conn.(*tls.Conn).Handshake()
		}
	}()
	endpoint, _ := url.Parse("tls://" + listener.Addr().String())
	db, err := New(config.Config{DatabaseAddress: endpoint.Host, DatabaseName: "wrong-name.test",
		DatabaseNamespace: "nekotori", DatabaseCA: caPath, ClientCert: clientCertPath,
		ClientKey: clientKeyPath, DatabaseTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	err = db.Health(ctx)
	var hostnameError x509.HostnameError
	if !errors.As(err, &hostnameError) {
		t.Fatalf("expected explicit TLS hostname verification failure, got %v", err)
	}
	if _, err := os.Stat(clientKeyPath); err != nil {
		t.Fatalf("test client key disappeared: %v", err)
	}
	if _, err := os.Stat(clientCertPath); err != nil {
		t.Fatalf("test client certificate disappeared: %v", err)
	}
}

func isRemoteCode(err error, code string) bool {
	var remote *RemoteError
	return errors.As(err, &remote) && remote.Code == code
}

func makeTestCA(t *testing.T) (*x509.Certificate, *ecdsa.PrivateKey, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "NekoDB test CA"},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return certificate, key, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func issueTestCertificate(t *testing.T, dir string, ca *x509.Certificate, caKey *ecdsa.PrivateKey, name, dnsName, appID string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, BasicConstraintsValid: true}
	if dnsName != "" {
		template.DNSNames = []string{dnsName}
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
	} else {
		identity, _ := nekodbserver.URIForApplication(appID)
		template.URIs = []*url.URL{identity}
		template.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	privateKey, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPath, keyPath := filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")
	writeTestFile(t, certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	if err := privatefile.WriteNew(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateKey})); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func writeTestFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
}
