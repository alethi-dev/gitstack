// announcePlanRequired fires a global gs:plan-required DOM event for a 402
// plan_required ApiError, so shell.js can show the app-wide prompt: "Upgrade
// to Pro", or "Email us" for a fair-use ceiling (details.contact_email). It is a no-op for any other error, and transport-agnostic so every
// widget mutation layer can funnel plan-gated failures through one place.
export function announcePlanRequired(err: {
  status?: number;
  code?: string;
  message?: string;
  details?: Record<string, unknown>;
}): void {
  if (err.status !== 402 || err.code !== "plan_required") {
    return;
  }
  const url =
    typeof err.details?.upgrade_url === "string" ? err.details.upgrade_url : "/marketing#pricing";
  const contact = typeof err.details?.contact_email === "string" ? err.details.contact_email : "";
  window.dispatchEvent(
    new CustomEvent("gs:plan-required", {
      detail: { message: err.message, url, contact },
    }),
  );
}
