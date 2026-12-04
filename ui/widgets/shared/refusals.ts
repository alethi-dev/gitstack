// What a refused comment, reply or LGTM says when the repo itself refused
// the viewer (a block, a denounce in its trust list): a plain sentence in
// place of the API's code and message, which are written for the CLI.
// Anything else is not a refusal of the viewer, and gets null.

interface RefusalLike {
  code?: string;
  details?: Record<string, unknown>;
}

export function refusalText(err: unknown): string | null {
  const api = err as RefusalLike | undefined;
  switch (api?.code) {
    case "vouch_denounced": {
      const where = api.details?.source;
      return typeof where === "string" && where !== ""
        ? `You are denounced in ${where}`
        : "You are denounced in this repository's trust list";
    }
    case "vouch_unavailable":
      return "The trust list could not be read. Try again in a moment.";
    case "blocked":
      return "The maintainers of this repository blocked you";
  }
  return null;
}
