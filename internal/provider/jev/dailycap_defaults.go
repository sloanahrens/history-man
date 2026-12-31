package jev

// The defaults that stand in when a Reranker leaves its spend settings unset.

// DefaultDailyCapUSD is the ceiling, in dollars, on one local day of
// reranking: 50 cents. The hosted reranker's spend is otherwise unbounded, so
// one day's reranking must not be able to use up the town's whole Jev cap.
const DefaultDailyCapUSD = 0.5

// DefaultUSDPerBillionTokens is the price of a billion tokens when the rerank
// block's usd_per_billion_tokens is unset or zero. The value was taken from
// gastown's patrols.jev_dispatch.usd_per_billion_tokens.
const DefaultUSDPerBillionTokens = 42.0
