package demoseed

// acmeWeb is the storefront: a React app whose pieces use each other (the
// UI kit's Button and Input, formatMoney, useCart, the typed API client).
// Five landed stacks, R1-R9; Priya's checkout stack, R10-R11, waits on the
// demo user's review.
var acmeWeb = repoSpec{
	Name:         "acme-web",
	RootAt:       "2026-08-05T17:00:00Z",
	Root:         acmeWebRoot,
	Writers:      []person{priya, theo, jun},
	GitHubRepo:   "acme-web",
	GitHubRepoID: 424243,
	Stacks: []stackSpec{
		{
			Branch: "app-shell",
			Author: priya,
			At:     "2026-08-12T10:00:00Z",
			Landed: &landSpec{At: "2026-08-14T18:20:00Z", By: priya, ID: landID(21)},
			Reviews: []reviewSpec{
				{Title: "web: app shell and routes", Files: files("src/App.tsx", webApp, "src/routes.tsx", webRoutesV1), LGTMs: lgtm(theo, "2026-08-13T10:00:00Z")},
				{Title: "web: typed API client", Files: files("src/api/client.ts", webClientV1), LGTMs: lgtm(jun, "2026-08-14T15:00:00Z")},
			},
		},
		{
			Branch: "ui-kit",
			Author: priya,
			At:     "2026-08-19T13:30:00Z",
			Landed: &landSpec{At: "2026-08-21T16:10:00Z", By: priya, ID: landID(22)},
			Reviews: []reviewSpec{
				{Title: "ui: design tokens", Files: files("src/ui/tokens.ts", webTokens), LGTMs: lgtm(theo, "2026-08-20T09:30:00Z")},
				{Title: "ui: Button and Input", Files: files("src/ui/Button.tsx", webButton, "src/ui/Input.tsx", webInput), LGTMs: lgtm(theo, "2026-08-21T11:15:00Z")},
			},
		},
		{
			Branch: "format-money",
			Author: priya,
			At:     "2026-08-25T15:00:00Z",
			Landed: &landSpec{At: "2026-08-26T12:00:00Z", By: priya, ID: landID(23)},
			Reviews: []reviewSpec{
				{Title: "lib: formatMoney", Files: files("src/lib/money.ts", webMoney, "src/lib/money.test.ts", webMoneyTest), LGTMs: lgtm(demoUser, "2026-08-26T09:00:00Z")},
			},
		},
		{
			Branch: "catalog",
			Author: theo,
			At:     "2026-09-02T10:00:00Z",
			Landed: &landSpec{At: "2026-09-05T17:30:00Z", By: theo, ID: landID(24)},
			Reviews: []reviewSpec{
				{Title: "api: list products", Files: files("src/api/client.ts", webClientV2), LGTMs: lgtm(priya, "2026-09-03T14:00:00Z")},
				{
					Title: "catalog: product list page",
					Files: files("src/catalog/ProductList.tsx", webProductList, "src/catalog/ProductCard.tsx", webProductCardV1, "src/routes.tsx", webRoutesV2),
					Threads: []threadSpec{{
						By: priya, At: "2026-09-04T10:20:00Z",
						Body:     "Prices should go through `formatMoney` so JPY doesn't render with cents.",
						Replies:  []replySpec{{By: theo, At: "2026-09-04T16:00:00Z", Body: "Switched `ProductCard` over."}},
						Resolved: &eventSpec{theo, "2026-09-04T16:01:00Z"},
					}},
					LGTMs: lgtm(priya, "2026-09-05T11:00:00Z"),
				},
			},
		},
		{
			Branch: "cart",
			Author: priya,
			At:     "2026-09-15T11:00:00Z",
			Landed: &landSpec{At: "2026-09-18T15:45:00Z", By: priya, ID: landID(25)},
			Reviews: []reviewSpec{
				{Title: "cart: cart store", Files: files("src/cart/store.ts", webCartStore), LGTMs: lgtm(theo, "2026-09-16T10:30:00Z")},
				{Title: "cart: cart page and Add to cart", Files: files("src/cart/CartPage.tsx", webCartPage, "src/catalog/ProductCard.tsx", webProductCardV2, "src/routes.tsx", webRoutesV3), LGTMs: lgtm(jun, "2026-09-18T09:20:00Z")},
			},
		},
		{
			Branch:      "checkout-redesign",
			Author:      priya,
			At:          "2026-10-01T20:00:00Z",
			Description: "A one-page checkout\n\nCheckout is three pages today and we lose a third of buyers between them. R10 adds the card form; R11 puts it on one page with the cart and charges through the API.",
			Reviews: []reviewSpec{
				{
					Title:     "checkout: card form component",
					Files:     files("src/checkout/CardForm.tsx", webCardForm),
					Reviewers: []person{demoUser},
					Checks:    webPassing("2026-10-01T20:06:00Z"),
					LGTMs:     lgtm(theo, "2026-10-02T11:00:00Z"),
				},
				{
					Title:     "checkout: one-page checkout",
					Files:     files("src/checkout/Checkout.tsx", webCheckout, "src/routes.tsx", webRoutesV4),
					Reviewers: []person{demoUser},
					Checks:    webPassing("2026-10-01T20:08:00Z"),
				},
			},
		},
	},
	Issues: []issueSpec{
		{Number: 1, Title: "Prices in JPY show two decimals", Author: theo, Labels: []string{"bug"}, At: "2026-09-01T09:00:00Z", ClosedAt: "2026-09-05T17:35:00Z", Comments: 1,
			Body: "¥1200 renders as ¥12.00."},
		{Number: 2, Title: "One-page checkout", Author: priya, Labels: []string{"feature", "checkout"}, At: "2026-09-24T10:00:00Z", Comments: 3,
			Body: "Analytics shows a third of buyers drop between the cart, address and payment pages. Put them on one page."},
		{Number: 3, Title: "Cart empties on reload", Author: jun, Labels: []string{"bug", "cart"}, At: "2026-09-27T16:40:00Z", Comments: 1,
			Body: "The cart store lives in memory only. Persist it to localStorage."},
	},
}

func webPassing(at string) []checkSpec {
	return []checkSpec{{Name: "build", State: "success", At: at}, {Name: "test", State: "success", At: at}}
}

var acmeWebRoot = map[string]string{
	"README.md": src(`# acme-web

Acme's storefront and checkout, in React and TypeScript. It talks to
acme-pay for everything that moves money.

´´´sh
npm install
npm run dev
´´´

| Folder | What lives there |
| --- | --- |
| ´src/ui´ | design tokens, Button, Input |
| ´src/lib´ | formatting helpers |
| ´src/api´ | the typed acme-pay client |
| ´src/catalog´ | product list |
| ´src/cart´ | cart store and page |
| ´src/checkout´ | checkout |
`),
	"package.json": `{
  "name": "acme-web",
  "private": true,
  "type": "module",
  "scripts": {
    "dev": "vite",
    "build": "tsc && vite build",
    "test": "vitest run"
  },
  "dependencies": {
    "react": "^19.0.0",
    "react-dom": "^19.0.0"
  },
  "devDependencies": {
    "typescript": "^5.6.0",
    "vite": "^6.0.0",
    "vitest": "^2.1.0"
  }
}
`,
	"tsconfig.json": `{
  "compilerOptions": {
    "target": "ES2022",
    "module": "ESNext",
    "moduleResolution": "bundler",
    "jsx": "react-jsx",
    "strict": true
  },
  "include": ["src"]
}
`,
	"index.html": `<!doctype html>
<html lang="en">
  <head>
    <meta charset="utf-8" />
    <title>Acme</title>
  </head>
  <body>
    <div id="root"></div>
    <script type="module" src="/src/main.tsx"></script>
  </body>
</html>
`,
	"src/main.tsx": `import { createRoot } from "react-dom/client";
import { App } from "./App";

createRoot(document.getElementById("root")!).render(<App />);
`,
	"src/App.tsx": `export function App() {
  return <h1>Acme</h1>;
}
`,
	".gitstack/policy.star": `def review(r):
    return [lgtms(1)]
`,
}

const webApp = `import { routes } from "./routes";

export function App() {
  const page = routes[window.location.pathname] ?? routes["/"];
  return (
    <main className="app">
      <header>
        <a href="/">Acme</a>
        <a href="/cart">Cart</a>
      </header>
      {page()}
    </main>
  );
}
`

const webRoutesV1 = `import type { ReactNode } from "react";

export const routes: Record<string, () => ReactNode> = {
  "/": () => <p>Welcome to Acme.</p>,
};
`

const webRoutesV2 = `import type { ReactNode } from "react";
import { ProductList } from "./catalog/ProductList";

export const routes: Record<string, () => ReactNode> = {
  "/": () => <ProductList />,
};
`

const webRoutesV3 = `import type { ReactNode } from "react";
import { CartPage } from "./cart/CartPage";
import { ProductList } from "./catalog/ProductList";

export const routes: Record<string, () => ReactNode> = {
  "/": () => <ProductList />,
  "/cart": () => <CartPage />,
};
`

const webRoutesV4 = `import type { ReactNode } from "react";
import { CartPage } from "./cart/CartPage";
import { ProductList } from "./catalog/ProductList";
import { Checkout } from "./checkout/Checkout";

export const routes: Record<string, () => ReactNode> = {
  "/": () => <ProductList />,
  "/cart": () => <CartPage />,
  "/checkout": () => <Checkout />,
};
`

const webClientV1 = `export type Money = { minor: number; currency: string };

export type Charge = { id: string; amount: Money };

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch("/api" + path, {
    method,
    headers: body ? { "Content-Type": "application/json" } : undefined,
    body: body ? JSON.stringify(body) : undefined,
  });
  if (!res.ok) throw new Error(method + " " + path + ": " + res.status);
  return res.json() as Promise<T>;
}

export function charge(cardToken: string, amount: Money): Promise<Charge> {
  return request<Charge>("POST", "/charges", { card_token: cardToken, amount });
}
`

const webClientV2 = `export type Money = { minor: number; currency: string };

export type Charge = { id: string; amount: Money };

export type Product = { id: string; name: string; price: Money; imageURL: string };

async function request<T>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch("/api" + path, {
    method,
    headers: body ? { "Content-Type": "application/json" } : undefined,
    body: body ? JSON.stringify(body) : undefined,
  });
  if (!res.ok) throw new Error(method + " " + path + ": " + res.status);
  return res.json() as Promise<T>;
}

export function charge(cardToken: string, amount: Money): Promise<Charge> {
  return request<Charge>("POST", "/charges", { card_token: cardToken, amount });
}

export function listProducts(): Promise<Product[]> {
  return request<Product[]>("GET", "/products");
}
`

const webTokens = `// Design tokens: every color and space in the app comes from here.
export const color = {
  ink: "#14171f",
  muted: "#5b6372",
  accent: "#2f6fed",
  danger: "#c8372d",
  surface: "#ffffff",
  line: "#dde1e8",
};

export const space = { xs: 4, sm: 8, md: 12, lg: 20, xl: 32 };

export const radius = 6;
`

const webButton = `import type { ButtonHTMLAttributes } from "react";
import { color, radius, space } from "./tokens";

type Props = ButtonHTMLAttributes<HTMLButtonElement> & { variant?: "primary" | "secondary" };

export function Button({ variant = "primary", style, ...rest }: Props) {
  const primary = variant === "primary";
  return (
    <button
      {...rest}
      style={{
        padding: space.sm + "px " + space.lg + "px",
        borderRadius: radius,
        border: "1px solid " + (primary ? color.accent : color.line),
        background: primary ? color.accent : color.surface,
        color: primary ? "#fff" : color.ink,
        opacity: rest.disabled ? 0.5 : 1,
        ...style,
      }}
    />
  );
}
`

const webInput = `import type { InputHTMLAttributes } from "react";
import { color, radius, space } from "./tokens";

type Props = InputHTMLAttributes<HTMLInputElement> & { label: string };

export function Input({ label, ...rest }: Props) {
  return (
    <label style={{ display: "grid", gap: space.xs, color: color.muted }}>
      {label}
      <input
        {...rest}
        style={{ padding: space.sm, borderRadius: radius, border: "1px solid " + color.line }}
      />
    </label>
  );
}
`

const webMoney = `import type { Money } from "../api/client";

const zeroDecimal = new Set(["JPY", "KRW"]);

// formatMoney renders an amount for people: "$12.50", "¥1,200".
export function formatMoney(m: Money, locale = navigator.language): string {
  const digits = zeroDecimal.has(m.currency) ? 0 : 2;
  return new Intl.NumberFormat(locale, { style: "currency", currency: m.currency }).format(
    m.minor / 10 ** digits,
  );
}

// addMoney sums amounts in one currency.
export function addMoney(currency: string, amounts: Money[]): Money {
  return { currency, minor: amounts.reduce((sum, a) => sum + a.minor, 0) };
}
`

const webMoneyTest = `import { describe, expect, it } from "vitest";
import { addMoney, formatMoney } from "./money";

describe("formatMoney", () => {
  it("keeps JPY whole", () => {
    expect(formatMoney({ minor: 1200, currency: "JPY" }, "en-US")).toBe("¥1,200");
  });
  it("puts USD in dollars", () => {
    expect(formatMoney({ minor: 1250, currency: "USD" }, "en-US")).toBe("$12.50");
  });
});

describe("addMoney", () => {
  it("sums minor units", () => {
    expect(addMoney("USD", [{ minor: 100, currency: "USD" }, { minor: 250, currency: "USD" }]).minor).toBe(350);
  });
});
`

const webProductList = `import { useEffect, useState } from "react";
import { listProducts, type Product } from "../api/client";
import { ProductCard } from "./ProductCard";

export function ProductList() {
  const [products, setProducts] = useState<Product[] | null>(null);
  useEffect(() => {
    listProducts().then(setProducts);
  }, []);
  if (!products) return <p>Loading…</p>;
  return (
    <ul className="grid">
      {products.map((p) => (
        <ProductCard key={p.id} product={p} />
      ))}
    </ul>
  );
}
`

const webProductCardV1 = `import type { Product } from "../api/client";
import { formatMoney } from "../lib/money";

export function ProductCard({ product }: { product: Product }) {
  return (
    <li className="card">
      <img src={product.imageURL} alt="" />
      <h3>{product.name}</h3>
      <p>{formatMoney(product.price)}</p>
    </li>
  );
}
`

const webProductCardV2 = `import type { Product } from "../api/client";
import { useCart } from "../cart/store";
import { formatMoney } from "../lib/money";
import { Button } from "../ui/Button";

export function ProductCard({ product }: { product: Product }) {
  const cart = useCart();
  return (
    <li className="card">
      <img src={product.imageURL} alt="" />
      <h3>{product.name}</h3>
      <p>{formatMoney(product.price)}</p>
      <Button variant="secondary" onClick={() => cart.add(product)}>
        Add to cart
      </Button>
    </li>
  );
}
`

const webCartStore = `import { useSyncExternalStore } from "react";
import type { Money, Product } from "../api/client";
import { addMoney } from "../lib/money";

export type CartLine = { product: Product; quantity: number };

let lines: CartLine[] = [];
const listeners = new Set<() => void>();

function emit() {
  listeners.forEach((l) => l());
}

export const cart = {
  add(product: Product) {
    const line = lines.find((l) => l.product.id === product.id);
    lines = line
      ? lines.map((l) => (l === line ? { ...l, quantity: l.quantity + 1 } : l))
      : [...lines, { product, quantity: 1 }];
    emit();
  },
  remove(productID: string) {
    lines = lines.filter((l) => l.product.id !== productID);
    emit();
  },
  clear() {
    lines = [];
    emit();
  },
  total(currency: string): Money {
    return addMoney(
      currency,
      lines.map((l) => ({ currency, minor: l.product.price.minor * l.quantity })),
    );
  },
};

// useCart re-renders its component whenever the cart changes.
export function useCart() {
  useSyncExternalStore(
    (l) => {
      listeners.add(l);
      return () => listeners.delete(l);
    },
    () => lines,
  );
  return { lines, ...cart };
}
`

const webCartPage = `import { formatMoney } from "../lib/money";
import { Button } from "../ui/Button";
import { useCart } from "./store";

export function CartPage() {
  const cart = useCart();
  if (cart.lines.length === 0) return <p>Your cart is empty.</p>;
  return (
    <section>
      <h2>Cart</h2>
      <ul>
        {cart.lines.map((l) => (
          <li key={l.product.id}>
            {l.quantity} × {l.product.name} {formatMoney(l.product.price)}
            <Button variant="secondary" onClick={() => cart.remove(l.product.id)}>
              Remove
            </Button>
          </li>
        ))}
      </ul>
      <p>Total {formatMoney(cart.total("USD"))}</p>
      <a href="/checkout">Check out</a>
    </section>
  );
}
`

const webCardForm = `import { useState } from "react";
import { Button } from "../ui/Button";
import { Input } from "../ui/Input";

type Props = { onToken: (token: string) => void; payLabel: string };

// CardForm collects card details and hands back a processor token; the
// card number never reaches our servers.
export function CardForm({ onToken, payLabel }: Props) {
  const [number, setNumber] = useState("");
  const [expiry, setExpiry] = useState("");
  const [cvc, setCvc] = useState("");
  const valid = number.replace(/\s/g, "").length >= 15 && expiry.length === 5 && cvc.length >= 3;

  return (
    <form
      onSubmit={async (e) => {
        e.preventDefault();
        onToken(await tokenize(number, expiry, cvc));
      }}
    >
      <Input label="Card number" value={number} onChange={(e) => setNumber(e.target.value)} />
      <Input label="Expiry" placeholder="MM/YY" value={expiry} onChange={(e) => setExpiry(e.target.value)} />
      <Input label="CVC" value={cvc} onChange={(e) => setCvc(e.target.value)} />
      <Button disabled={!valid}>{payLabel}</Button>
    </form>
  );
}

declare function tokenize(number: string, expiry: string, cvc: string): Promise<string>;
`

const webCheckout = `import { useState } from "react";
import { charge } from "../api/client";
import { useCart } from "../cart/store";
import { formatMoney } from "../lib/money";
import { CardForm } from "./CardForm";

export function Checkout() {
  const cart = useCart();
  const [status, setStatus] = useState<"idle" | "paying" | "paid" | "failed">("idle");
  const total = cart.total("USD");

  if (status === "paid") return <p>Thanks! Your order is on its way.</p>;
  return (
    <section>
      <h2>Checkout</h2>
      <ul>
        {cart.lines.map((l) => (
          <li key={l.product.id}>
            {l.quantity} × {l.product.name}
          </li>
        ))}
      </ul>
      <CardForm
        payLabel={"Pay " + formatMoney(total)}
        onToken={async (token) => {
          setStatus("paying");
          try {
            await charge(token, total);
            cart.clear();
            setStatus("paid");
          } catch {
            setStatus("failed");
          }
        }}
      />
      {status === "failed" && <p role="alert">The payment did not go through.</p>}
    </section>
  );
}
`
