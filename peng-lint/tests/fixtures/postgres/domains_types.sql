CREATE DOMAIN positive_int AS int CHECK (VALUE > 0);
ALTER DOMAIN positive_int ADD CONSTRAINT nonzero CHECK (VALUE <> 0);
ALTER TABLE users ALTER COLUMN bio DROP NOT NULL;
ALTER TABLE users ALTER COLUMN bio DROP DEFAULT;
CREATE TABLE IF NOT EXISTS t (id smallint, at timestamp(3), big integer);
