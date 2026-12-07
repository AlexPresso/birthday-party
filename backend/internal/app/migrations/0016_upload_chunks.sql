-- Upload chunks ------------------------------------------------------------------------
--
-- The largest media request a browser sends, in MiB: a bigger file arrives in
-- several requests. The default stays under the 100 MB common proxies accept.
ALTER TABLE product_configuration
    ADD COLUMN chunk_size_mb INTEGER NOT NULL DEFAULT 50 CHECK (chunk_size_mb BETWEEN 1 AND 1024);
