CREATE TABLE IF NOT EXISTS monitors (
    id                  BIGINT AUTO_INCREMENT PRIMARY KEY,
    name                VARCHAR(255)  NOT NULL,
    type                VARCHAR(16)   NOT NULL DEFAULT 'http',
    url                 VARCHAR(2048) NOT NULL DEFAULT '',
    method              VARCHAR(10)   NOT NULL DEFAULT 'GET',
    headers             TEXT          NULL,
    body                TEXT          NULL,
    interval_sec        INT           NOT NULL DEFAULT 60,
    timeout_sec         INT           NOT NULL DEFAULT 30,
    retry_interval_sec  INT           NOT NULL DEFAULT 60,
    max_retries         INT           NOT NULL DEFAULT 0,
    accepted_codes      VARCHAR(255)  NOT NULL DEFAULT '200-299',
    keyword             VARCHAR(1024) NOT NULL DEFAULT '',
    keyword_invert      TINYINT(1)    NOT NULL DEFAULT 0,
    keyword_regex       TINYINT(1)    NOT NULL DEFAULT 0,
    expect_headers      TEXT          NULL,
    ignore_tls          TINYINT(1)    NOT NULL DEFAULT 0,
    max_redirects       INT           NOT NULL DEFAULT 10,
    vless_link          TEXT          NULL,
    active              TINYINT(1)    NOT NULL DEFAULT 1,
    notify_cooldown_sec INT           NOT NULL DEFAULT 0,
    resend_every        INT           NOT NULL DEFAULT 0,
    notify_on_recovery  TINYINT(1)    NOT NULL DEFAULT 1,
    created_at          DATETIME      NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at          DATETIME      NOT NULL DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS heartbeats (
    id         BIGINT AUTO_INCREMENT PRIMARY KEY,
    monitor_id BIGINT       NOT NULL,
    status     TINYINT      NOT NULL,
    latency_ms INT          NOT NULL DEFAULT 0,
    http_code  SMALLINT     NOT NULL DEFAULT 0,
    message    VARCHAR(512) NOT NULL DEFAULT '',
    important  TINYINT(1)   NOT NULL DEFAULT 0,
    created_at DATETIME     NOT NULL,
    KEY idx_monitor_time (monitor_id, created_at),
    KEY idx_important (monitor_id, important, created_at),
    KEY idx_created (created_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS stats_hourly (
    monitor_id  BIGINT   NOT NULL,
    hour        DATETIME NOT NULL,
    up          INT      NOT NULL DEFAULT 0,
    down        INT      NOT NULL DEFAULT 0,
    latency_sum BIGINT   NOT NULL DEFAULT 0,
    latency_cnt INT      NOT NULL DEFAULT 0,
    PRIMARY KEY (monitor_id, hour)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS notifications (
    id         BIGINT AUTO_INCREMENT PRIMARY KEY,
    name       VARCHAR(255) NOT NULL,
    bot_token  VARCHAR(255) NOT NULL,
    chat_id    VARCHAR(64)  NOT NULL,
    thread_id  BIGINT       NOT NULL DEFAULT 0,
    silent     TINYINT(1)   NOT NULL DEFAULT 0,
    is_default TINYINT(1)   NOT NULL DEFAULT 0
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS monitor_notifications (
    monitor_id      BIGINT NOT NULL,
    notification_id BIGINT NOT NULL,
    PRIMARY KEY (monitor_id, notification_id),
    KEY idx_notification (notification_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;

CREATE TABLE IF NOT EXISTS monitor_state (
    monitor_id       BIGINT     NOT NULL PRIMARY KEY,
    last_status      TINYINT    NOT NULL DEFAULT -1,
    last_stable      TINYINT    NOT NULL DEFAULT -1,
    fail_count       INT        NOT NULL DEFAULT 0,
    down_count       INT        NOT NULL DEFAULT 0,
    down_notified    TINYINT(1) NOT NULL DEFAULT 0,
    last_notified_at DATETIME   NULL,
    down_since       DATETIME   NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
