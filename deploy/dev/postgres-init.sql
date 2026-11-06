-- Two roles: the owner runs migrations and partition maintenance; the app role
-- serves requests and cannot alter or delete audit history.
CREATE ROLE ek8s_owner LOGIN PASSWORD 'ek8s_owner_dev';
CREATE ROLE ek8s_app LOGIN PASSWORD 'ek8s_app_dev';
CREATE DATABASE ek8s OWNER ek8s_owner;
