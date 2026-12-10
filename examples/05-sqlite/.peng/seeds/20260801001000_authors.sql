-- Seed: authors
--
-- This file runs inside a peng-managed transaction. Any SQL error
-- aborts it and the seed is not recorded as applied.

INSERT INTO authors (name, slug) VALUES
    ('Ursula K. Le Guin', 'ursula-k-le-guin'),
    ('Octavia E. Butler', 'octavia-e-butler'),
    ('Ted Chiang',        'ted-chiang');
