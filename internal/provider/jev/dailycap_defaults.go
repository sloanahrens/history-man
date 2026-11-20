package jev

// The defaults that stand in when a Reranker leaves its spend settings unset.

// DefaultDailyCapUSD is the ceiling, in dollars, on one local day of
// reranking: 50 cents. hm-0ds found the hosted reranker's spend unbounded, and
// it used up the town's whole Jev cap on 2026-11-20.
const DefaultDailyCapUSD = 0.5

// DefaultUSDPerBillionTokens is the price of a billion tokens: the value
// gastown's patrols.jev_dispatch.usd_per_billion_tokens holds at this date, a
// default until hm-aya reads it from config.
const DefaultUSDPerBillionTokens = 42.0
