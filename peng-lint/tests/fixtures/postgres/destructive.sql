ALTER TABLE users DROP COLUMN legacy;
DROP TABLE audit_log;
ALTER TABLE users RENAME COLUMN name TO full_name;
ALTER TABLE accounts RENAME TO customers;
TRUNCATE invoices CASCADE;
