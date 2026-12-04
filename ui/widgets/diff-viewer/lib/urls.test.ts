import { describe, expect, it } from "vitest";
import {
  commentDeleteUrl,
  commentEditUrl,
  reviewSubmitUrl,
  threadReplyUrl,
  threadResolveUrl,
  threadUnresolveUrl,
} from "./urls";

const ctx = { repo: "acme/foo", reviewId: "R5", patchset: 2 };

describe("urls", () => {
  it("reviewSubmitUrl takes review_id in the path and names the viewed patchset", () => {
    expect(reviewSubmitUrl(ctx)).toBe("/api/v1/repos/acme/foo/reviews/R5/submit?view_patchset=2");
  });

  it("threadReplyUrl carries ?review_id (read from query server-side) and the viewed patchset", () => {
    expect(threadReplyUrl(ctx, "01ROOT")).toBe(
      "/api/v1/repos/acme/foo/threads/01ROOT/reply?review_id=R5&view_patchset=2",
    );
  });

  it("commentEditUrl + commentDeleteUrl carry ?review_id", () => {
    expect(commentEditUrl(ctx, "01C")).toBe(
      "/api/v1/repos/acme/foo/comments/01C/edit?review_id=R5&view_patchset=2",
    );
    expect(commentDeleteUrl(ctx, "01C")).toBe(
      "/api/v1/repos/acme/foo/comments/01C/delete?review_id=R5&view_patchset=2",
    );
  });

  it("thread resolve/unresolve URLs carry ?review_id", () => {
    expect(threadResolveUrl(ctx, "01ROOT")).toBe(
      "/api/v1/repos/acme/foo/threads/01ROOT/resolve?review_id=R5&view_patchset=2",
    );
    expect(threadUnresolveUrl(ctx, "01ROOT")).toBe(
      "/api/v1/repos/acme/foo/threads/01ROOT/unresolve?review_id=R5&view_patchset=2",
    );
  });
});
