---
name: charting
description: Choose and refine visual encodings of authorized data.
---

A controlled chart refers to a successful read in the current run. Use dimensions for categories and series, measures for numeric axes, and preserve identifiers when categories repeat. Include the unit and time interval when relevant. For refinements, obtain a fresh source and retain the prior intent except for the requested changes. Keep unlimited policies visible as labels and missing values distinct from zero.

Choose a read that contains every requested axis. For usage by provider or model group across hours or days, use `getUsageBreakdown` with the matching `group_by` and `step`. Use its `source_tool_call_id` with `render_chart`. The preset `chart_metrics` time series combines providers and cannot supply a provider axis. A heatmap uses two category fields and one numeric value.
