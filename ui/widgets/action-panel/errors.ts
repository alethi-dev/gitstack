// Error shaping for panel mutations: an ApiError (or anything thrown) to the
// inline banner text.
import { refusalText } from "../shared/refusals";
import type { ApiError } from "./mutations";

export function actionErrorMessage(err: unknown): string {
  const refused = refusalText(err);
  if (refused) return refused;
  const api = err as Partial<ApiError> | undefined;
  const message = api?.message || (err instanceof Error ? err.message : "action failed");
  if (api?.code) return `${api.code}: ${message}`;
  return message;
}

// staleTipMessage is the banner for a land refused as stale_tip: a review
// it would merge has commits the page has not shown.
export function staleTipMessage(err: ApiError): string {
  const id = err.details?.review_id;
  const which = typeof id === "string" && id ? id : "A review in this stack";
  return `${which} changed since this page loaded. Check the new commits, then land again.`;
}

// reconnectURL is where to send a viewer whose GitHub sign-in GitStack can
// no longer use: the auth_url of a github_user_auth_required answer, else
// null.
export function reconnectURL(err: unknown): string | null {
  const api = err as Partial<ApiError> | undefined;
  if (api?.code !== "github_user_auth_required") return null;
  const url = api.details?.auth_url;
  return typeof url === "string" && url.startsWith("/") ? url : null;
}
