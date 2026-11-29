---
name: charting
description: Choose and refine visual encodings of authorized data.
---

A controlled chart refers to a successful read in the current run. Use dimensions for categories and series, measures for numeric axes, and preserve identifiers when categories repeat. Include the unit and time interval when relevant. For refinements, obtain a fresh source and retain the prior intent except for the requested changes. Keep unlimited policies visible as labels and missing values distinct from zero.

When a chart request leaves the measure open, use requests by hour over the requested range and offer alternatives such as cost or latency in one line. Preserve an explicit measure or one established by the conversation. If the available reads cannot supply it, explain that limitation without displaying an unrelated chart.

Choose a read that contains every requested axis. For usage by provider or model group across hours or days, use `getUsageBreakdown` with the matching `group_by` and `step`. Use its `source_tool_call_id` with `render_chart`. The preset `chart_metrics` time series combines providers and cannot supply a provider axis. A heatmap uses two category fields and one numeric value.

Use a bar chart for a numeric comparison across named categories when the user asks for a chart. Put the requested grouping on the category axis. A finer identifier within each group belongs in the series. A table can accompany that plot. Keep the full authorized population unless the user requests a filter, rank cutoff or narrower scope. For quota measures, the bar renderer labels explicitly unlimited keys beside the finite bars, so leave those keys in the source. A zero balance is a numeric observation. State whether repeated categories are split by series or summed.
