CREATE TABLE bilibili_extension_devices (
    principal_id TEXT NOT NULL,
    source_id TEXT NOT NULL,
    account_id TEXT NOT NULL,
    device_fingerprint TEXT NOT NULL,
    PRIMARY KEY (principal_id, source_id, account_id),
    FOREIGN KEY (principal_id, source_id, account_id)
        REFERENCES accounts(principal_id, source_id, account_id) ON DELETE CASCADE
);
