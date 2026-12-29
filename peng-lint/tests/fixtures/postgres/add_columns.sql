ALTER TABLE users ADD COLUMN email text NOT NULL;
ALTER TABLE users ADD COLUMN created_at timestamp DEFAULT now();
ALTER TABLE users ADD COLUMN score int;
ALTER TABLE users ADD COLUMN id2 serial PRIMARY KEY;
ALTER TABLE users ADD COLUMN code char(4);
ALTER TABLE users ADD COLUMN title varchar(255);
