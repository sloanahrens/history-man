create extension if not exists vector;

create table documents (
  id bigserial primary key,
  kind text not null,
  rig text not null,
  source_id text not null,
  title text not null,
  body text not null,
  metadata jsonb not null default '{}',
  provenance jsonb not null default '{}',
  content_hash text not null,
  source_updated_at timestamptz,
  synced_at timestamptz not null default now(),
  deleted_at timestamptz,
  unique (kind, rig, source_id)
);
create index documents_metadata_gin on documents using gin (metadata jsonb_path_ops);
create index documents_kind_rig on documents (kind, rig);

create table chunks (
  id bigserial primary key,
  document_id bigint not null references documents(id) on delete cascade,
  ordinal int not null,
  text text not null,
  tsv tsvector generated always as (to_tsvector('english', text)) stored,
  provenance jsonb not null default '{}',
  unique (document_id, ordinal)
);
create index chunks_tsv_gin on chunks using gin (tsv);

create table chunk_embeddings (
  chunk_id bigint not null references chunks(id) on delete cascade,
  model text not null,
  dim int not null,
  embedding vector not null,
  primary key (chunk_id, model)
);

create table sync_cursors (
  source text not null,
  rig text not null,
  cursor jsonb not null,
  ran_at timestamptz not null,
  primary key (source, rig)
);
