// Process-wide widget runtime singletons. Every widget on the page imports
// `store` and `sse` from here instead of calling createStore()/createSSEBus()
// at its own module scope — so an aggregate ActionPanel saves after a mutation
// notifies the same store DiffViewer and ReviewSignals render from, and all
// widgets share one ref-counted EventSource per repo.
//
// ES modules are evaluated once per graph, so these constants are true
// singletons across every widget chunk that imports this module.
import { createSSEBus, type HoldableSSEBus } from "./sse";
import { createStore, type Store } from "./store";

export const sse: HoldableSSEBus = createSSEBus();
export const store: Store = createStore({ sse });
