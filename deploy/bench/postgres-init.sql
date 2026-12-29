-- The capacity benchmark's own Postgres (deploy/bench/run.sh). The same two roles as
-- deploy/dev/postgres-init.sql, in a database of its own that is removed after every run.
CREATE ROLE aduana_owner LOGIN PASSWORD 'aduana_owner_bench';
CREATE ROLE aduana_app LOGIN PASSWORD 'aduana_app_bench';
CREATE DATABASE aduana_bench OWNER aduana_owner;
\c aduana_bench
-- For the report's "where Postgres spent its time".
CREATE EXTENSION pg_stat_statements;
