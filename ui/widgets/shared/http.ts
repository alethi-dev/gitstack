// The error and result shapes the widget mutation layers share, and the one
// place a non-OK response becomes an ApiError.
import type { AggregateReview, ApiErrorEnvelope } from "./api-types";

export interface ApiError {
  code: string;
  message: string;
  details?: Record<string, unknown>;
  status: number;
}

// A mutation's post-mutation aggregate and its strong ETag.
export interface MutationResult {
  body: AggregateReview;
  etag: string;
}

// apiErrorFrom reads a non-OK response's {"error":{...}} envelope into an
// ApiError, or falls back to http_<status> when the body is not one.
export async function apiErrorFrom(res: Response): Promise<ApiError> {
  try {
    const env = (await res.json()) as Partial<ApiErrorEnvelope>;
    if (env.error) return { ...env.error, status: res.status };
  } catch {
    /* not JSON */
  }
  return { code: "http_" + res.status, message: res.statusText, status: res.status };
}
