-- Existing hosted versions keep their original packages/<id>/<version>/
-- keys. New imports publish only the objects under the winning digest.
ALTER TABLE versions ADD COLUMN package_digest TEXT NOT NULL DEFAULT '';
