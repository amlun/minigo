-- Development-only demo account. Do not mount this script in a business deployment.
CREATE EXTENSION IF NOT EXISTS pgcrypto;
INSERT INTO users (id, name, phone, password, status)
VALUES (1, 'demo', '13800138000', crypt('password123', gen_salt('bf', 10)), 0);
