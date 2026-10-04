-- One row per interactive call (query, context, related): what was asked,
-- by whom, how the call ended and where its time went. hm status reads the
-- last hour; sync purges rows older than 30 days.
create table query_log (
  id bigserial primary key,
  at timestamptz not null default now(),
  command text not null,
  caller text not null default '',
  query text not null,
  outcome text not null,
  gate_wait_ms int, embed_ms int, search_ms int, rerank_ms int, total_ms int,
  hits int
);
create index query_log_at on query_log (at);
-- Age of work pending: status flags chunks left unembedded for too long.
alter table chunks add column created_at timestamptz not null default now();
