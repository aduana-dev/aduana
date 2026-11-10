-- Two roles: the owner runs migrations and partition maintenance; the app role
-- serves requests and cannot alter or delete audit history.
CREATE ROLE aduana_owner LOGIN PASSWORD 'aduana_owner_dev';
CREATE ROLE aduana_app LOGIN PASSWORD 'aduana_app_dev';
CREATE DATABASE aduana OWNER aduana_owner;
