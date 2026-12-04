package demoseed

// acme-pay's sources: a small but whole Go payments service whose packages
// use each other (money.Amount everywhere, the api helpers in every
// handler, the ledger from billing), so search and references in the code
// browser have something to find. Each file is named for its path; a
// trailing V2, V3... is a later version a landed review wrote.

var acmePayRoot = map[string]string{
	"README.md": src(`# acme-pay

The payments API behind Acme's checkout: charges, invoices, refunds, and the
double-entry ledger that records every cent of them.

## Layout

| Package | What it does |
| --- | --- |
| ´cmd/server´ | the HTTP server and its wiring |
| ´api´ | routes, handlers and JSON helpers |
| ´money´ | amounts with a currency |
| ´ledger´ | double-entry journal, balances and currency rates |
| ´billing´ | invoices, charges and refunds |
| ´customers´ | customer records |
| ´webhooks´ | signed event delivery to merchants |
| ´middleware´ | logging, metrics and idempotency keys |
| ´config´ | settings from the environment |

## Run it

´´´sh
export DATABASE_URL=postgres://localhost/acme_pay
go run ./cmd/server
curl localhost:8080/health
´´´

## How we review

Every change is a stack of small reviews on one branch. Push with ´gs push´,
carve reviews with ´gs review create´, and land them bottom-up with
´gs submit´. Each review needs one approval and green ´test´ and ´lint´ checks.
`),
	"go.mod": `module github.com/acme/acme-pay

go 1.24

require github.com/jackc/pgx/v5 v5.7.1
`,
	"cmd/server/main.go": serverMainV1,
	".gitstack/policy.toml": `# Landing rules for acme-pay.
[approvals]
min_lgtms = 1
owners_bypass = false

[checks]
enabled = true
required = ["test", "lint"]
`,
}

const ciWorkflow = `name: ci
on: [push]
jobs:
  test:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: postgres:16
        env:
          POSTGRES_PASSWORD: postgres
        ports: ["5432:5432"]
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version-file: go.mod
      - run: go test -race ./...
        env:
          DATABASE_URL: postgres://postgres:postgres@localhost:5432/postgres
  lint:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version-file: go.mod
      - uses: golangci/golangci-lint-action@v6
`

// --- cmd/server/main.go, as each stack that wired something left it ---

const serverMainV1 = `package main

import (
	"log"
	"net/http"
)

func main() {
	http.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})
	log.Fatal(http.ListenAndServe(":8080", nil))
}
`

const serverMainV2 = `package main

import (
	"log"
	"net/http"

	"github.com/acme/acme-pay/api"
	"github.com/acme/acme-pay/customers"
)

func main() {
	srv := &api.Server{
		Customers: customers.NewMemoryStore(),
	}
	log.Fatal(http.ListenAndServe(":8080", srv.Routes()))
}
`

const serverMainV3 = `package main

import (
	"log"
	"net/http"

	"github.com/acme/acme-pay/api"
	"github.com/acme/acme-pay/billing"
	"github.com/acme/acme-pay/customers"
	"github.com/acme/acme-pay/ledger"
	"github.com/acme/acme-pay/middleware"
)

func main() {
	srv := &api.Server{
		Customers: customers.NewMemoryStore(),
		Invoices:  billing.NewMemoryInvoices(),
		Journal:   &ledger.Journal{},
	}
	log.Fatal(http.ListenAndServe(":8080", middleware.Logging(srv.Routes())))
}
`

const serverMainV4 = `package main

import (
	"context"
	"log"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/acme-pay/api"
	"github.com/acme/acme-pay/billing"
	"github.com/acme/acme-pay/config"
	"github.com/acme/acme-pay/customers"
	"github.com/acme/acme-pay/ledger"
	"github.com/acme/acme-pay/middleware"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	pool, err := pgxpool.New(context.Background(), cfg.DatabaseURL)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()

	srv := &api.Server{
		Customers: customers.NewMemoryStore(),
		Invoices:  billing.NewMemoryInvoices(),
		Journal:   ledger.NewJournal(ledger.NewPostgresStore(pool)),
	}
	log.Printf("listening on %s", cfg.Addr)
	log.Fatal(http.ListenAndServe(cfg.Addr, middleware.Logging(srv.Routes())))
}
`

const serverMainV5 = `package main

import (
	"context"
	"log"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/acme/acme-pay/api"
	"github.com/acme/acme-pay/billing"
	"github.com/acme/acme-pay/config"
	"github.com/acme/acme-pay/customers"
	"github.com/acme/acme-pay/ledger"
	"github.com/acme/acme-pay/middleware"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatal(err)
	}
	pool, err := pgxpool.New(context.Background(), cfg.DatabaseURL)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()

	srv := &api.Server{
		Customers: customers.NewMemoryStore(),
		Invoices:  billing.NewMemoryInvoices(),
		Journal:   ledger.NewJournal(ledger.NewPostgresStore(pool)),
	}
	metrics := middleware.NewMetrics()

	var h http.Handler = srv.Routes()
	h = middleware.Idempotency(middleware.NewKeyStore(), h)
	h = metrics.Wrap(h)
	h = middleware.Logging(h)

	mux := http.NewServeMux()
	mux.Handle("/metrics", metrics)
	mux.Handle("/", h)

	log.Printf("listening on %s", cfg.Addr)
	log.Fatal(http.ListenAndServe(cfg.Addr, mux))
}
`

// --- money ---

const moneyAmount = `package money

import "errors"

// Currency is an ISO 4217 code such as "USD".
type Currency string

// Amount is a quantity of money in its currency's minor units: cents for
// USD, yen for JPY. Never use a float for money.
type Amount struct {
	Minor    int64
	Currency Currency
}

// ErrCurrencyMismatch is returned when two amounts in different currencies
// are combined.
var ErrCurrencyMismatch = errors.New("money: currency mismatch")

// New returns minor units of currency c.
func New(minor int64, c Currency) Amount {
	return Amount{Minor: minor, Currency: c}
}

// Add returns a+b. Both must be in the same currency.
func (a Amount) Add(b Amount) (Amount, error) {
	if a.Currency != b.Currency {
		return Amount{}, ErrCurrencyMismatch
	}
	return Amount{Minor: a.Minor + b.Minor, Currency: a.Currency}, nil
}

// Sub returns a-b. Both must be in the same currency.
func (a Amount) Sub(b Amount) (Amount, error) {
	return a.Add(b.Neg())
}

// Neg returns -a.
func (a Amount) Neg() Amount {
	return Amount{Minor: -a.Minor, Currency: a.Currency}
}

// IsZero reports whether a is zero.
func (a Amount) IsZero() bool { return a.Minor == 0 }

// IsNegative reports whether a is below zero.
func (a Amount) IsNegative() bool { return a.Minor < 0 }
`

const moneyFormat = `package money

import "fmt"

// minorDigits is how many decimal places each currency's minor unit has.
var minorDigits = map[Currency]int{"USD": 2, "EUR": 2, "GBP": 2, "JPY": 0}

// String formats a for logs and receipts: "12.50 USD", "-3.05 EUR",
// "1200 JPY".
func (a Amount) String() string {
	digits := minorDigits[a.Currency]
	if digits == 0 {
		return fmt.Sprintf("%d %s", a.Minor, a.Currency)
	}
	unit := int64(1)
	for i := 0; i < digits; i++ {
		unit *= 10
	}
	sign, m := "", a.Minor
	if m < 0 {
		sign, m = "-", -m
	}
	return fmt.Sprintf("%s%d.%0*d %s", sign, m/unit, digits, m%unit, a.Currency)
}
`

const moneyTest = `package money

import "testing"

func TestAddRefusesMixedCurrencies(t *testing.T) {
	if _, err := New(100, "USD").Add(New(100, "EUR")); err != ErrCurrencyMismatch {
		t.Fatalf("Add(USD, EUR) error = %v, want ErrCurrencyMismatch", err)
	}
}

func TestString(t *testing.T) {
	for _, tc := range []struct {
		in   Amount
		want string
	}{
		{New(1250, "USD"), "12.50 USD"},
		{New(-305, "EUR"), "-3.05 EUR"},
		{New(1200, "JPY"), "1200 JPY"},
	} {
		if got := tc.in.String(); got != tc.want {
			t.Errorf("%#v.String() = %q, want %q", tc.in, got, tc.want)
		}
	}
}
`

// --- ledger ---

const ledgerJournal = `package ledger

import (
	"context"
	"errors"
	"time"

	"github.com/acme/acme-pay/money"
)

// Entry is one side of a transaction: Amount moved into Account. Debits
// are positive, credits negative.
type Entry struct {
	Account string
	Amount  money.Amount
}

// Txn is a balanced set of entries recorded together.
type Txn struct {
	ID      string
	At      time.Time
	Memo    string
	Entries []Entry
}

// ErrUnbalanced is returned for a transaction whose entries do not sum to
// zero in every currency.
var ErrUnbalanced = errors.New("ledger: transaction does not balance")

// Journal is the append-only list of transactions.
type Journal struct {
	store Store
	txns  []Txn
}

// Record appends t if it balances.
func (j *Journal) Record(ctx context.Context, t Txn) error {
	if err := balanced(t); err != nil {
		return err
	}
	if j.store != nil {
		if err := j.store.Append(ctx, t); err != nil {
			return err
		}
	}
	j.txns = append(j.txns, t)
	return nil
}

func balanced(t Txn) error {
	sums := map[money.Currency]int64{}
	for _, e := range t.Entries {
		sums[e.Amount.Currency] += e.Amount.Minor
	}
	for _, s := range sums {
		if s != 0 {
			return ErrUnbalanced
		}
	}
	return nil
}
`

const ledgerBalance = `package ledger

import "github.com/acme/acme-pay/money"

// Balance is an account's balance in each currency it holds.
func (j *Journal) Balance(account string) map[money.Currency]money.Amount {
	out := map[money.Currency]money.Amount{}
	for _, t := range j.txns {
		for _, e := range t.Entries {
			if e.Account != account {
				continue
			}
			cur, ok := out[e.Amount.Currency]
			if !ok {
				out[e.Amount.Currency] = e.Amount
				continue
			}
			out[e.Amount.Currency], _ = cur.Add(e.Amount)
		}
	}
	return out
}
`

const ledgerBalanceTest = `package ledger

import (
	"context"
	"testing"

	"github.com/acme/acme-pay/money"
)

func TestBalancePerCurrency(t *testing.T) {
	var j Journal
	ctx := context.Background()
	must(t, j.Record(ctx, Txn{Entries: []Entry{
		{Account: "cash", Amount: money.New(500, "USD")},
		{Account: "revenue", Amount: money.New(-500, "USD")},
	}}))
	must(t, j.Record(ctx, Txn{Entries: []Entry{
		{Account: "cash", Amount: money.New(300, "EUR")},
		{Account: "revenue", Amount: money.New(-300, "EUR")},
	}}))
	got := j.Balance("cash")
	if got["USD"].Minor != 500 || got["EUR"].Minor != 300 {
		t.Fatalf("Balance(cash) = %v", got)
	}
}

func TestRecordRefusesUnbalanced(t *testing.T) {
	var j Journal
	err := j.Record(context.Background(), Txn{Entries: []Entry{
		{Account: "cash", Amount: money.New(500, "USD")},
	}})
	if err != ErrUnbalanced {
		t.Fatalf("Record error = %v, want ErrUnbalanced", err)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
`

const ledgerStore = `package ledger

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store persists the journal's transactions.
type Store interface {
	Append(ctx context.Context, t Txn) error
}

// NewJournal is a journal that writes every transaction to s.
func NewJournal(s Store) *Journal {
	return &Journal{store: s}
}

// PostgresStore keeps transactions in the ledger_txns and ledger_entries
// tables.
type PostgresStore struct {
	pool *pgxpool.Pool
}

// NewPostgresStore returns a store on pool.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{pool: pool}
}

// Append writes t and its entries in one database transaction.
func (s *PostgresStore) Append(ctx context.Context, t Txn) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			"INSERT INTO ledger_txns (id, at, memo) VALUES ($1, $2, $3)",
			t.ID, t.At, t.Memo); err != nil {
			return fmt.Errorf("insert txn %s: %w", t.ID, err)
		}
		for _, e := range t.Entries {
			if _, err := tx.Exec(ctx,
				"INSERT INTO ledger_entries (txn_id, account, minor, currency) VALUES ($1, $2, $3, $4)",
				t.ID, e.Account, e.Amount.Minor, e.Amount.Currency); err != nil {
				return fmt.Errorf("insert entry for %s: %w", t.ID, err)
			}
		}
		return nil
	})
}
`

const ledgerRates = `package ledger

import (
	"fmt"
	"sync"
	"time"

	"github.com/acme/acme-pay/money"
)

// Rates holds the day's conversion rates, one per currency pair.
type Rates struct {
	mu    sync.RWMutex
	day   time.Time
	rates map[[2]money.Currency]float64
}

// Set records the rate for converting from into to.
func (r *Rates) Set(from, to money.Currency, rate float64, day time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.rates == nil {
		r.rates = map[[2]money.Currency]float64{}
	}
	r.rates[[2]money.Currency{from, to}] = rate
	r.day = day
}

// Rate is today's rate from from into to.
func (r *Rates) Rate(from, to money.Currency) (float64, error) {
	if from == to {
		return 1, nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	rate, ok := r.rates[[2]money.Currency{from, to}]
	if !ok {
		return 0, fmt.Errorf("ledger: no rate from %s to %s", from, to)
	}
	return rate, nil
}
`

// --- customers ---

const customersCustomer = `package customers

import (
	"errors"
	"sync"
	"time"
)

// Customer is someone who pays a merchant through Acme.
type Customer struct {
	ID            string    ´json:"id"´
	Email         string    ´json:"email"´
	Name          string    ´json:"name"´
	DefaultCardID string    ´json:"default_card_id,omitempty"´
	CreatedAt     time.Time ´json:"created_at"´
}

// ErrNotFound is returned for a customer id nobody has.
var ErrNotFound = errors.New("customers: not found")

// Store looks customers up and saves new ones.
type Store interface {
	ByID(id string) (Customer, error)
	Create(c Customer) error
}

// MemoryStore is a Store in memory, for tests and local runs.
type MemoryStore struct {
	mu   sync.RWMutex
	byID map[string]Customer
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{byID: map[string]Customer{}}
}

func (s *MemoryStore) ByID(id string) (Customer, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.byID[id]
	if !ok {
		return Customer{}, ErrNotFound
	}
	return c, nil
}

func (s *MemoryStore) Create(c Customer) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byID[c.ID] = c
	return nil
}
`

// --- api ---

const apiJSON = `package api

import (
	"encoding/json"
	"net/http"
)

// writeJSON writes v as the response body with status.
func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// readJSON decodes the request body into v, refusing unknown fields.
func readJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// writeError writes {"error": msg} with status.
func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
`

const apiRouterV0 = `package api

import "net/http"

// Server is the payments API: its stores, and the routes over them.
type Server struct{}

// Routes is every API route.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	return mux
}
`

const apiRouterV1 = `package api

import (
	"net/http"

	"github.com/acme/acme-pay/customers"
)

// Server is the payments API: its stores, and the routes over them.
type Server struct {
	Customers customers.Store
}

// Routes is every API route.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /customers/{id}", s.getCustomer)
	return mux
}
`

const apiRouterV2 = `package api

import (
	"net/http"

	"github.com/acme/acme-pay/billing"
	"github.com/acme/acme-pay/customers"
	"github.com/acme/acme-pay/ledger"
)

// Server is the payments API: its stores, and the routes over them.
type Server struct {
	Customers customers.Store
	Invoices  billing.Invoices
	Journal   *ledger.Journal
	Processor billing.Processor
}

// Routes is every API route.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /customers/{id}", s.getCustomer)
	mux.HandleFunc("POST /invoices/{id}/pay", s.payInvoice)
	return mux
}
`

// apiRouterV3 is apiRouterV2 with the refunds route (the open refund-api
// stack).
const apiRouterV3 = `package api

import (
	"net/http"

	"github.com/acme/acme-pay/billing"
	"github.com/acme/acme-pay/customers"
	"github.com/acme/acme-pay/ledger"
)

// Server is the payments API: its stores, and the routes over them.
type Server struct {
	Customers customers.Store
	Invoices  billing.Invoices
	Journal   *ledger.Journal
	Processor billing.Processor
	Refunds   billing.Refunder
}

// Routes is every API route.
func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	mux.HandleFunc("GET /customers/{id}", s.getCustomer)
	mux.HandleFunc("POST /invoices/{id}/pay", s.payInvoice)
	mux.HandleFunc("POST /refunds", s.createRefund)
	return mux
}
`

const apiCustomers = `package api

import (
	"errors"
	"net/http"

	"github.com/acme/acme-pay/customers"
)

// getCustomer serves GET /customers/{id}.
func (s *Server) getCustomer(w http.ResponseWriter, r *http.Request) {
	c, err := s.Customers.ByID(r.PathValue("id"))
	if errors.Is(err, customers.ErrNotFound) {
		writeError(w, http.StatusNotFound, "no such customer")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "lookup failed")
		return
	}
	writeJSON(w, http.StatusOK, c)
}
`

const apiInvoices = `package api

import (
	"errors"
	"net/http"

	"github.com/acme/acme-pay/billing"
)

type payRequest struct {
	CardID string ´json:"card_id"´
}

// payInvoice serves POST /invoices/{id}/pay: it charges the card and
// records the payment in the ledger.
func (s *Server) payInvoice(w http.ResponseWriter, r *http.Request) {
	var req payRequest
	if err := readJSON(r, &req); err != nil || req.CardID == "" {
		writeError(w, http.StatusBadRequest, "card_id is required")
		return
	}
	inv, err := s.Invoices.ByID(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, "no such invoice")
		return
	}
	chargeID, err := billing.PayInvoice(r.Context(), s.Processor, s.Journal, inv, req.CardID)
	if errors.Is(err, billing.ErrAlreadyPaid) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "charge failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"charge_id": chargeID})
}
`

// --- billing ---

const billingInvoice = `package billing

import (
	"errors"
	"sync"
	"time"

	"github.com/acme/acme-pay/money"
)

// Invoice is what a customer owes for one billing period.
type Invoice struct {
	ID         string
	CustomerID string
	Lines      []Line
	Currency   money.Currency
	DueAt      time.Time
	PaidAt     *time.Time
}

// Line is one priced item on an invoice.
type Line struct {
	Description string
	Quantity    int64
	UnitAmount  money.Amount
}

// Total is the sum of the invoice's lines.
func (inv *Invoice) Total() money.Amount {
	total := money.New(0, inv.Currency)
	for _, l := range inv.Lines {
		total.Minor += l.Quantity * l.UnitAmount.Minor
	}
	return total
}

// Invoices looks invoices up.
type Invoices interface {
	ByID(id string) (*Invoice, error)
}

// MemoryInvoices is Invoices in memory, for tests and local runs.
type MemoryInvoices struct {
	mu   sync.Mutex
	byID map[string]*Invoice
}

// NewMemoryInvoices returns an empty MemoryInvoices.
func NewMemoryInvoices() *MemoryInvoices {
	return &MemoryInvoices{byID: map[string]*Invoice{}}
}

func (m *MemoryInvoices) ByID(id string) (*Invoice, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	inv, ok := m.byID[id]
	if !ok {
		return nil, errors.New("billing: no such invoice")
	}
	return inv, nil
}
`

const billingCharge = `package billing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/acme/acme-pay/ledger"
	"github.com/acme/acme-pay/money"
)

// Processor charges a saved card at the payment processor.
type Processor interface {
	Charge(ctx context.Context, cardID string, amount money.Amount) (chargeID string, err error)
}

// ErrAlreadyPaid is returned for an invoice that has been paid.
var ErrAlreadyPaid = errors.New("billing: invoice is already paid")

// PayInvoice charges inv's total to the card, marks it paid, and records
// the payment in the journal: cash up, receivables down.
func PayInvoice(ctx context.Context, p Processor, j *ledger.Journal, inv *Invoice, cardID string) (string, error) {
	if inv.PaidAt != nil {
		return "", ErrAlreadyPaid
	}
	total := inv.Total()
	id, err := p.Charge(ctx, cardID, total)
	if err != nil {
		return "", fmt.Errorf("charge invoice %s: %w", inv.ID, err)
	}
	now := time.Now()
	inv.PaidAt = &now
	err = j.Record(ctx, ledger.Txn{
		ID:   "pay_" + inv.ID,
		At:   now,
		Memo: "invoice " + inv.ID + " paid by " + id,
		Entries: []ledger.Entry{
			{Account: "cash", Amount: total},
			{Account: "receivables", Amount: total.Neg()},
		},
	})
	return id, err
}
`

const billingChargeTest = `package billing

import (
	"context"
	"testing"

	"github.com/acme/acme-pay/ledger"
	"github.com/acme/acme-pay/money"
)

type fakeProcessor struct{ charged money.Amount }

func (f *fakeProcessor) Charge(_ context.Context, _ string, a money.Amount) (string, error) {
	f.charged = a
	return "ch_1", nil
}

func TestPayInvoiceRecordsTheLedger(t *testing.T) {
	inv := &Invoice{ID: "in_1", Currency: "USD", Lines: []Line{
		{Description: "Pro plan", Quantity: 1, UnitAmount: money.New(4900, "USD")},
	}}
	var j ledger.Journal
	p := &fakeProcessor{}
	if _, err := PayInvoice(context.Background(), p, &j, inv, "card_1"); err != nil {
		t.Fatal(err)
	}
	if p.charged.Minor != 4900 {
		t.Errorf("charged %v, want 49.00 USD", p.charged)
	}
	if got := j.Balance("cash")["USD"].Minor; got != 4900 {
		t.Errorf("cash = %d, want 4900", got)
	}
	if _, err := PayInvoice(context.Background(), p, &j, inv, "card_1"); err != ErrAlreadyPaid {
		t.Errorf("second PayInvoice error = %v, want ErrAlreadyPaid", err)
	}
}
`

// --- middleware ---

const middlewareLogging = `package middleware

import (
	"log/slog"
	"net/http"
	"time"
)

// Logging logs one structured line per request: method, path, status and
// how long it took.
func Logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(rec, r)
		slog.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration", time.Since(start),
		)
	})
}

// statusRecorder remembers the status a handler wrote.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}
`

const middlewareIdempotency = `package middleware

import (
	"bytes"
	"net/http"
	"sync"
)

// KeyStore remembers the response to each idempotency key.
type KeyStore struct {
	mu   sync.Mutex
	seen map[string]saved
}

type saved struct {
	status int
	body   []byte
}

// NewKeyStore returns an empty KeyStore.
func NewKeyStore() *KeyStore {
	return &KeyStore{seen: map[string]saved{}}
}

// Idempotency replays the first response to a POST that carries an
// Idempotency-Key header the store has seen, so a client retrying after a
// timeout never charges a card twice.
func Idempotency(store *KeyStore, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Idempotency-Key")
		if r.Method != http.MethodPost || key == "" {
			next.ServeHTTP(w, r)
			return
		}
		store.mu.Lock()
		prev, ok := store.seen[key]
		store.mu.Unlock()
		if ok {
			w.WriteHeader(prev.status)
			w.Write(prev.body)
			return
		}
		rec := &bodyRecorder{statusRecorder: statusRecorder{ResponseWriter: w, status: http.StatusOK}}
		next.ServeHTTP(rec, r)
		store.mu.Lock()
		store.seen[key] = saved{status: rec.status, body: rec.buf.Bytes()}
		store.mu.Unlock()
	})
}

// bodyRecorder keeps a copy of what the handler wrote.
type bodyRecorder struct {
	statusRecorder
	buf bytes.Buffer
}

func (r *bodyRecorder) Write(p []byte) (int, error) {
	r.buf.Write(p)
	return r.statusRecorder.Write(p)
}
`

const middlewareMetrics = `package middleware

import (
	"fmt"
	"net/http"
	"sort"
	"sync"
	"time"
)

// Metrics counts requests and their latency by method and status, and
// serves them in the Prometheus text format.
type Metrics struct {
	mu       sync.Mutex
	requests map[string]int64
	seconds  map[string]float64
}

// NewMetrics returns empty metrics.
func NewMetrics() *Metrics {
	return &Metrics{requests: map[string]int64{}, seconds: map[string]float64{}}
}

// Wrap counts every request next serves.
func (m *Metrics) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(rec, r)
		key := fmt.Sprintf("method=%q,status=\"%d\"", r.Method, rec.status)
		m.mu.Lock()
		m.requests[key]++
		m.seconds[key] += time.Since(start).Seconds()
		m.mu.Unlock()
	})
}

// ServeHTTP writes the counters.
func (m *Metrics) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	keys := make([]string, 0, len(m.requests))
	for k := range m.requests {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(w, "http_requests_total{%s} %d\n", k, m.requests[k])
		fmt.Fprintf(w, "http_request_seconds_sum{%s} %f\n", k, m.seconds[k])
	}
}
`

// --- config ---

const configConfig = `package config

import (
	"errors"
	"os"
)

// Config is the server's settings, read from the environment.
type Config struct {
	Addr          string // ACME_ADDR, default ":8080"
	DatabaseURL   string // DATABASE_URL, required
	ProcessorKey  string // PROCESSOR_API_KEY, required
	WebhookSecret string // WEBHOOK_SECRET, required
}

// Load reads the config from the environment.
func Load() (Config, error) {
	c := Config{
		Addr:          getenv("ACME_ADDR", ":8080"),
		DatabaseURL:   os.Getenv("DATABASE_URL"),
		ProcessorKey:  os.Getenv("PROCESSOR_API_KEY"),
		WebhookSecret: os.Getenv("WEBHOOK_SECRET"),
	}
	var missing []error
	for name, v := range map[string]string{
		"DATABASE_URL":      c.DatabaseURL,
		"PROCESSOR_API_KEY": c.ProcessorKey,
		"WEBHOOK_SECRET":    c.WebhookSecret,
	} {
		if v == "" {
			missing = append(missing, errors.New(name+" is not set"))
		}
	}
	return c, errors.Join(missing...)
}

func getenv(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
`

// --- webhooks ---

const webhooksSign = `package webhooks

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// Sign is the signature merchants check on every webhook: a hex HMAC-SHA256
// of the body under the merchant's secret.
func Sign(secret, body []byte) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// Verify reports whether sig is body's signature under secret.
func Verify(secret, body []byte, sig string) bool {
	want, err := hex.DecodeString(sig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), want)
}
`

const webhooksDeliver = `package webhooks

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"
)

// Event is one thing that happened on a merchant's account.
type Event struct {
	ID      string          ´json:"id"´
	Type    string          ´json:"type"´ // "invoice.paid", "charge.refunded", ...
	Created time.Time       ´json:"created"´
	Data    json.RawMessage ´json:"data"´
}

// Deliverer posts signed events to merchants' endpoints.
type Deliverer struct {
	Client *http.Client
	Secret []byte
}

// Deliver posts ev to endpoint once. Any status but 2xx is an error.
func (d *Deliverer) Deliver(ctx context.Context, endpoint string, ev Event) error {
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Acme-Signature", Sign(d.Secret, body))
	resp, err := d.Client.Do(req)
	if err != nil {
		return fmt.Errorf("deliver %s: %w", ev.ID, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("deliver %s: endpoint answered %s", ev.ID, resp.Status)
	}
	return nil
}
`

// The webhook-retries stack (open). R25's thread is on line 16, the delay.
const webhooksRetry = `package webhooks

import (
	"context"
	"time"
)

// Send delivers ev to endpoint, retrying a failed delivery with
// exponential backoff until it succeeds or attempts run out.
func (d *Deliverer) Send(ctx context.Context, endpoint string, ev Event, attempts int) error {
	var err error
	for i := 0; i < attempts; i++ {
		if err = d.Deliver(ctx, endpoint, ev); err == nil {
			return nil
		}
		delay := time.Second << i
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}
`

const webhooksDeadLetter = `package webhooks

import (
	"sync"
	"time"
)

// Parked is a webhook that failed every retry.
type Parked struct {
	Event    Event
	Endpoint string
	LastErr  string
	ParkedAt time.Time
}

// DeadLetters holds parked webhooks until someone replays them.
type DeadLetters struct {
	mu     sync.Mutex
	parked []Parked
}

// Park records a webhook that could not be delivered.
func (d *DeadLetters) Park(p Parked) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.parked = append(d.parked, p)
}

// Drain returns every parked webhook and empties the queue.
func (d *DeadLetters) Drain() []Parked {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := d.parked
	d.parked = nil
	return out
}
`

// webhooksDeadLetterTest's second test is wrong (it expects the newest
// webhook first): the reason R26's test check fails.
const webhooksDeadLetterTest = `package webhooks

import "testing"

func TestDrainEmptiesQueue(t *testing.T) {
	var d DeadLetters
	d.Park(Parked{Event: Event{ID: "evt_1"}})
	d.Park(Parked{Event: Event{ID: "evt_2"}})
	if got := len(d.Drain()); got != 2 {
		t.Fatalf("Drain returned %d webhooks, want 2", got)
	}
	if got := len(d.Drain()); got != 0 {
		t.Fatalf("second Drain returned %d webhooks, want 0", got)
	}
}

func TestDrainKeepsOrder(t *testing.T) {
	var d DeadLetters
	d.Park(Parked{Event: Event{ID: "evt_1"}})
	d.Park(Parked{Event: Event{ID: "evt_2"}})
	got := d.Drain()
	if got[0].Event.ID != "evt_2" {
		t.Fatalf("first drained = %s, want evt_2", got[0].Event.ID)
	}
}
`

// --- the add-auth stack (open) ---
//
// The homepage's autoplay tour searches for CheckPassword, opens
// auth/hash.go on add-auth and follows the name to its use in
// auth/login.go (req.Password), where line 23 carries R23's thread: keep
// those in place.

const authUser = `package auth

// User represents an authenticated application user.
type User struct {
	ID       int64
	Username string
	PassHash string
}
`

const authHash = `package auth

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
)

// HashPassword returns a SHA-256 hex digest of the given password.
// In production use bcrypt; this is the demo implementation.
func HashPassword(password string) string {
	sum := sha256.Sum256([]byte(password))
	return hex.EncodeToString(sum[:])
}

// CheckPassword reports whether password matches the stored hash. The
// comparison takes the same time however much of the hash matches.
func CheckPassword(password, hash string) bool {
	return subtle.ConstantTimeCompare([]byte(HashPassword(password)), []byte(hash)) == 1
}
`

var authLogin = src(`package auth

import (
	"encoding/json"
	"net/http"
)

// LoginRequest is the JSON body for POST /login.
type LoginRequest struct {
	Username string ´json:"username"´
	Password string ´json:"password"´
}

// LoginHandler handles POST /login and returns a session token on success.
func LoginHandler(store UserStore) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var req LoginRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		u, ok := store.ByUsername(req.Username)
		if !ok || !CheckPassword(req.Password, u.PassHash) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	}
}

// UserStore is the minimal interface LoginHandler needs.
type UserStore interface {
	ByUsername(name string) (*User, bool)
}
`)

var uiLogin = src(`package ui

import "net/http"

// LoginPage serves the HTML login form at GET /login.
func LoginPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(loginHTML))
}

const loginHTML = ´<!DOCTYPE html>
<html>
<head><title>Login</title></head>
<body>
  <form method="POST" action="/login">
    <label>Username: <input name="username" type="text"></label>
    <label>Password: <input name="password" type="password"></label>
    <button type="submit">Sign in</button>
  </form>
</body>
</html>
´
`)

// --- the refund-api stack (open) ---

const billingRefund = `package billing

import (
	"context"
	"errors"
	"time"

	"github.com/acme/acme-pay/ledger"
	"github.com/acme/acme-pay/money"
)

// Refund returns part or all of a charge to the customer.
type Refund struct {
	ID       string
	ChargeID string
	Amount   money.Amount // at most what is left of the charge
	Reason   string
	At       time.Time
}

// ErrOverRefund is returned for a refund larger than what is left of the
// charge.
var ErrOverRefund = errors.New("billing: refund exceeds the charge")

// Refunder issues refunds against charges.
type Refunder interface {
	Refund(ctx context.Context, chargeID string, amount money.Amount, reason string) (Refund, error)
}

// Entries are the ledger entries a refund records: cash leaves, and
// revenue goes back down by the same amount.
func (r Refund) Entries() []ledger.Entry {
	return []ledger.Entry{
		{Account: "cash", Amount: r.Amount.Neg()},
		{Account: "revenue", Amount: r.Amount},
	}
}
`

const apiRefunds = `package api

import (
	"errors"
	"net/http"

	"github.com/acme/acme-pay/billing"
	"github.com/acme/acme-pay/ledger"
	"github.com/acme/acme-pay/money"
)

// refundRequest is the JSON body for POST /refunds.
type refundRequest struct {
	ChargeID string ´json:"charge_id"´
	Amount   int64  ´json:"amount"´
	Currency string ´json:"currency"´
	Reason   string ´json:"reason"´
}

// createRefund serves POST /refunds.
func (s *Server) createRefund(w http.ResponseWriter, r *http.Request) {
	var req refundRequest
	if err := readJSON(r, &req); err != nil || req.Amount <= 0 {
		writeError(w, http.StatusBadRequest, "charge_id and a positive amount are required")
		return
	}
	amount := money.New(req.Amount, money.Currency(req.Currency))
	refund, err := s.Refunds.Refund(r.Context(), req.ChargeID, amount, req.Reason)
	if errors.Is(err, billing.ErrOverRefund) {
		writeError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err != nil {
		writeError(w, http.StatusBadGateway, "refund failed")
		return
	}
	txn := ledger.Txn{ID: "refund_" + refund.ID, At: refund.At, Memo: refund.Reason, Entries: refund.Entries()}
	if err := s.Journal.Record(r.Context(), txn); err != nil {
		writeError(w, http.StatusInternalServerError, "refund issued but not recorded")
		return
	}
	writeJSON(w, http.StatusCreated, refund)
}
`

// --- the ledger-rounding stack (open) ---

const ledgerRound = `package ledger

import (
	"math"

	"github.com/acme/acme-pay/money"
)

// Convert converts a into currency to at today's rate, rounding half to
// even so that rounding errors cancel out over many conversions instead of
// drifting up.
func (r *Rates) Convert(a money.Amount, to money.Currency) (money.Amount, error) {
	rate, err := r.Rate(a.Currency, to)
	if err != nil {
		return money.Amount{}, err
	}
	return money.New(int64(math.RoundToEven(float64(a.Minor)*rate)), to), nil
}
`

const ledgerRoundTest = `package ledger

import (
	"testing"
	"time"

	"github.com/acme/acme-pay/money"
)

func TestConvertRoundsHalfToEven(t *testing.T) {
	var r Rates
	r.Set("JPY", "USD", 0.1, time.Now())
	for _, tc := range []struct {
		in   int64
		want int64
	}{
		{25, 2}, // 2.5 -> 2
		{35, 4}, // 3.5 -> 4
		{100, 10},
	} {
		got, err := r.Convert(money.New(tc.in, "JPY"), "USD")
		if err != nil || got.Minor != tc.want {
			t.Errorf("Convert(%d JPY) = %v, %v; want %d", tc.in, got, err, tc.want)
		}
	}
}
`
