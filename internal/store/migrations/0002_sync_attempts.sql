-- The outcome of the latest sync attempt per (source, rig), success or
-- not. sync_cursors records only successes, so without this a (source, rig)
-- that has failed every run since install is indistinguishable from one
-- never tried.
create table sync_attempts (
  source text not null,
  rig text not null,
  attempted_at timestamptz not null,
  error text,  -- null: the attempt succeeded
  primary key (source, rig)
);
