---
title: Landed stacks show all their reviews
date: 2026-10-10
summary: A landed review's Stack rail now lists every review of its stack after the branch is cleaned up, instead of only the one you opened.
surface: web
fix: true
quiet: true
---

Cleaning up a fully landed stack deletes its branch, and with it the record
the review page used to draw the Stack rail. Opening any of its reviews
showed only that review, and the others were reachable only from the small
links in the landed line under the title.

The rail now lists every review that landed as part of the stack, base
first, each marked landed. That includes a stack landed in several batches.
