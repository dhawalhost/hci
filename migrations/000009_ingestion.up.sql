-- M3: Git/Markdown ingestion. Source cursor + append-only observations.
ALTER TABLE content_sources
  ADD COLUMN last_observed_token TEXT,
  ADD COLUMN last_synced_revision_id CHAR(26),
  ADD FOREIGN KEY (asset_id, last_synced_revision_id) REFERENCES content_revisions(asset_id, id);

ALTER TABLE source_observations
  ADD COLUMN asset_id CHAR(26) NOT NULL,
  ADD COLUMN location TEXT,
  ADD COLUMN outcome TEXT NOT NULL,
  ADD COLUMN revision_id CHAR(26),
  ADD COLUMN payload BYTEA,
  ADD COLUMN parser_version INTEGER,
  ADD COLUMN received_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  ALTER COLUMN observed_token SET NOT NULL,
  ALTER COLUMN source_hash SET NOT NULL,
  ADD CONSTRAINT source_observations_status_chk CHECK (parse_status IN ('parsed','unparseable','not_parsed')),
  ADD CONSTRAINT source_observations_outcome_chk
    CHECK (outcome IN ('imported','revision_created','unchanged','observed_only','unparseable','stale')),
  -- an unparseable snapshot is preserved verbatim; parsed ones are not duplicated here
  ADD CONSTRAINT source_observations_payload_chk CHECK ((parse_status = 'unparseable') = (payload IS NOT NULL)),
  ADD FOREIGN KEY (asset_id, source_id) REFERENCES content_sources(asset_id, id),
  ADD FOREIGN KEY (asset_id, revision_id) REFERENCES content_revisions(asset_id, id);

-- Natural idempotency key of re-ingestion: one observation per (source, token).
CREATE UNIQUE INDEX source_observations_token_uq ON source_observations(source_id, observed_token);
CREATE INDEX source_observations_source_idx ON source_observations(source_id, id);
CREATE INDEX content_sources_hash_idx ON content_sources(workspace_id, provider, external_account, last_observed_hash)
  WHERE last_observed_hash IS NOT NULL;
CREATE INDEX content_sources_location_idx ON content_sources(workspace_id, provider, external_account, location)
  WHERE location IS NOT NULL;

CREATE TRIGGER source_observations_immutable
BEFORE UPDATE OR DELETE ON source_observations
FOR EACH ROW EXECUTE FUNCTION forbid_history_mutation();
CREATE TRIGGER source_observations_no_truncate
BEFORE TRUNCATE ON source_observations
FOR EACH STATEMENT EXECUTE FUNCTION forbid_history_mutation();
