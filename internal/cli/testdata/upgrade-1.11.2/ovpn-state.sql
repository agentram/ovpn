PRAGMA foreign_keys=OFF;
BEGIN TRANSACTION;
CREATE TABLE servers (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL UNIQUE,
			role TEXT NOT NULL DEFAULT 'vpn',
			host TEXT NOT NULL,
			domain TEXT NOT NULL,
			ssh_user TEXT NOT NULL,
			ssh_port INTEGER NOT NULL DEFAULT 22,
			ssh_identity_file TEXT NOT NULL DEFAULT '',
			ssh_known_hosts_file TEXT NOT NULL DEFAULT '',
			ssh_strict_host_key INTEGER NOT NULL DEFAULT 1,
			xray_version TEXT NOT NULL,
			reality_private_key TEXT NOT NULL,
			reality_public_key TEXT NOT NULL,
			reality_short_ids TEXT NOT NULL,
			reality_server_name TEXT NOT NULL,
			reality_target TEXT NOT NULL,
			reality_min_client_version TEXT NOT NULL DEFAULT '',
			vless_client_encryption TEXT NOT NULL DEFAULT '',
			vless_server_decryption TEXT NOT NULL DEFAULT '',
			primary_profile TEXT NOT NULL DEFAULT 'vless-reality-tcp-vision',
			enabled_profiles TEXT NOT NULL DEFAULT 'vless-reality-tcp-vision',
			proxy_preset TEXT NOT NULL DEFAULT '',
			proxy_service_uuid TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			last_deploy_at TEXT
		);
INSERT INTO servers VALUES(1,'edge','vpn','192.0.2.10','vpn.example.test','root',22,'/home/operator/.ssh/id_ed25519','/home/operator/.ssh/known_hosts',1,'26.7.28','oPoT173RKCU3oA1DBzpJQMPEJDSXDP4qBSnbUk5eUH4','DRp5rczVcFFKimCdRqJM70vDyapvFjDU1ZSxaNFbKRc','5d37e30a0cb6db4e','www.trip.com','www.trip.com:443','','mlkem768x25519plus.native.0rtt.LdS5aAqwcWd1sVQ0RtUh_scK-JUqYhMcm9a5EYnOy8ky29MsexSkksoAquy1QfM1ZoSedWvPhma7_hpR-_sBO7PLt_wVIhgiHGlqxmiCaURNf4qNy_gHMLiWB_xQx2S1gBSej0maaTlaRsyq3zBYUiZgBiuSyna9KEsC3eyNX2indGSXhmEcYfCF67msj9uOuZC9N5IKZzBvwwad29zEMvXIPqDDV9tD-LlfuZnC2fp7cNpxSfkJDntWwbW2WLh-rPopf8iZ-xi40YoXrFkeLRMCQGFD-VIbo0hLk5nNNgQOeFC0wblnl2RN6hxug_p5z1s-ZSpXDYEKZ4ieIUiLSrOdoaRAPXgMiDHEw7IJPkBScagpIVpYMDg5UeAhiXJCyYaEtjFdsxqCRaUsc2Vc7iimzlmrr4tnlvC6B-uu5oeYncqlnZqPjTaM03zAsqt-xgsLl4YTzlwsa8OS_eRP_oxO9iwZ-6s9nJkdkEiZWfUKdYiysYKdJJwywnyJnnZZM-wO5UXDMsQVRSWxtpvMoHecj_Qs6_xiniEVCWO3N6GTtQB-XbiOktGKM2Oe8EY8M3wELcCW-UtvtgIHoriQKZmQytgao-c2S6Upq0BWuUWd-0pJtkmg90gmBsdqGJl270GZ8lU_UNAqyWx_nwOzaoEbEwOTbxxbP6d9fsOue_SHAzpHfDmsLno8bweA7ZIrwiokRVUVi3koKOu7ajABMNGCXzlDlmpmaEwrrJjJhCUkBiKRfrQtJkGRT-JZuIhv_ge4PXRCSThMJIZN1dpKnqtFMJt1zZiJlGgoFndYbXGmHFK8tpKIZJQkMMxbhwk7GFNLOvctJbxzxJQmGIx7jXKe_2cGZNmLHUxR2BIlc2cT_IebstS-WVWW9NUyZceqK6hcKjNk85FD6NTKHExw-ghNk4SJyoS3sYlLQfsJgcQ2u2FjK5aKUPuApkAu__IpmnCmcVZGWhw15kE61sASrqqTnGQ8UgRbIQAffIB1u6iWPGUUrTgGf1Fb3aEf7LORWiRFVCOZY8mE3ksZMWth94kXTGOYX5zP1JRDbNtaMKYRWoqT-Eh6bvogL3CZ4LBNS0xFLsA_sMmrZpVbrtmECtFsYTvIxKZtL2i1WdozW5DPrWPE5WuFmQzMFpyAZtMtMHZiKZlGaHwyEthxQ3nAMiZh9ZQOIYIk4nMh7nxBbAK0aWcCoTdI8TN9fja2ClW-k8DGlNkcdby0L0VH8mBHqOo2fep_yvZSOdFtuoQ4Q2Z8Y6BcJsI5kdMSl4m_y8cZBJw98UBcGOI1f1wjG7dwO8Maf7MJf4KRvssJW_ZoZZZlkLV-qepYHZWcIeeE1ZsQmIpH6uVayfnDL5QtT-c_n7QjmsdjHpixEkVybgNuBVxkSpa-LOBPVao7K5JiKTYLUazJ05sQjQS1T_fN5XIXf2p8pIKODdyMplLEKBIgpIm5GCWmfbpBfsO2NOtofbsRgyqglauLDhhEaHZinIaVg4yvnCByBZsrooFuHTsMoTJJW9UlIOUB_ySmSuovaoMN0WSzps3rTe3SX4iP1QLmCz1kYgFsz0jH1y71w5qFYlU','mlkem768x25519plus.native.600s.Fs0TDcIoNuPYUcnqF-GYHwqJ2T0ZgMfvX5ZD_j4Aj7Vp-F29YtXFfy-Jp8oV8TGZOJH3avJFnfYgNVycdMjCbA','vless-tcp-tls-selfsni-web','vless-xhttp-plain,vless-tcp-tls-selfsni-web,vless-xhttp-vlessenc','','',1,'2026-12-07T08:56:32Z','2026-12-07T08:56:32Z','2026-11-01T00:00:00Z');
CREATE TABLE users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_id INTEGER NOT NULL,
			username TEXT NOT NULL,
			uuid TEXT NOT NULL,
			email TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			expiry_date TEXT,
			traffic_limit_byte INTEGER,
			quota_enabled INTEGER NOT NULL DEFAULT 1,
			quota_blocked INTEGER NOT NULL DEFAULT 0,
			quota_blocked_at TEXT,
			notes TEXT NOT NULL DEFAULT '',
			tags_csv TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(server_id, username),
			UNIQUE(server_id, email),
			FOREIGN KEY(server_id) REFERENCES servers(id) ON DELETE CASCADE
		);
INSERT INTO users VALUES(1,1,'alice','11111111-1111-4111-8111-111111111111','alice@example.test',1,NULL,NULL,1,0,NULL,'','','2026-12-07T08:56:46Z','2026-12-07T08:56:46Z');
INSERT INTO users VALUES(2,1,'bob','22222222-2222-4222-8222-222222222222','bob@example.test',1,'2100-01-01T00:00:00Z',107374182400,1,0,NULL,'','','2026-12-07T08:56:46Z','2026-12-07T08:56:46Z');
INSERT INTO users VALUES(3,1,'carol','33333333-3333-4333-8333-333333333333','carol@example.test',0,NULL,NULL,1,0,NULL,'','','2026-12-07T08:56:46Z','2026-12-07T08:56:46Z');
CREATE TABLE user_tags (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER NOT NULL,
			tag TEXT NOT NULL,
			UNIQUE(user_id, tag),
			FOREIGN KEY(user_id) REFERENCES users(id) ON DELETE CASCADE
		);
CREATE TABLE deploy_revisions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_id INTEGER NOT NULL,
			revision TEXT NOT NULL,
			config_hash TEXT NOT NULL,
			applied_by TEXT NOT NULL,
			applied_at TEXT NOT NULL,
			status TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			FOREIGN KEY(server_id) REFERENCES servers(id) ON DELETE CASCADE
		);
CREATE TABLE backup_records (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_id INTEGER,
			type TEXT NOT NULL,
			path TEXT NOT NULL,
			sha256 TEXT NOT NULL,
			created_at TEXT NOT NULL,
			created_by TEXT NOT NULL,
			remote_path TEXT NOT NULL DEFAULT ''
		);
CREATE TABLE stats_cache (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			server_id INTEGER NOT NULL,
			email TEXT NOT NULL,
			window_type TEXT NOT NULL,
			window_start TEXT NOT NULL,
			uplink_bytes INTEGER NOT NULL,
			downlink_bytes INTEGER NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(server_id, email, window_type, window_start),
			FOREIGN KEY(server_id) REFERENCES servers(id) ON DELETE CASCADE
		);
CREATE TABLE proxy_backends (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			proxy_server_id INTEGER NOT NULL,
			backend_server_id INTEGER NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			priority INTEGER NOT NULL DEFAULT 100,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			UNIQUE(proxy_server_id, backend_server_id),
			FOREIGN KEY(proxy_server_id) REFERENCES servers(id) ON DELETE CASCADE,
			FOREIGN KEY(backend_server_id) REFERENCES servers(id) ON DELETE CASCADE
		);
INSERT INTO sqlite_sequence VALUES('servers',1);
INSERT INTO sqlite_sequence VALUES('users',3);
COMMIT;
