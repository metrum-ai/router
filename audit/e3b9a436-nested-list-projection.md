# Nested list projection in the upstream catalog smoke

The frozen e3b9a436 targeted embedded trial 3 failed assertion-2. The stream ended with RUN_FINISHED and the browser recorded no alert or capture failure. This investigation used the saved recording, with no model calls.

Marked parsed the second item in the first unordered list as two block children: text ending in “mock providers:” followed by a nested list whose first item starts with the code span “analysis” and a colon. The console renders that list as a nested ul inside the li. Browser innerText records a block break there. The old evaluator joined the sibling tokens with an empty string.

After the existing whitespace normalization, the old projection measured 2,783 UTF-16 code units and the saved answer measured 2,784. Removing only the ASCII space at zero-based offset 203 from the DOM string produced exact equality with the old projection. Projecting the nested list block separator produced exact equality with the entire saved answer; both normalized UTF-8 strings have SHA-256 237f17cd7f56a040f5e928eaefe9757d6bea9d444285cae0fea7227e8108bdcf.

Offline controls independently removed the separator, changed a weight, inserted a space inside a provider/model identifier, removed the end of the answer, substituted RUN_ERROR, or added a browser alert. Each still failed assertion-2. The historical 34dbb2b1 targeted embedded trial 5 still failed required-tool-0 and assertion-1. The original scores and recordings remain frozen.
