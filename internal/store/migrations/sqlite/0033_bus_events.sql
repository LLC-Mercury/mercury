-- Events shared between processes (MERCURY_EVENTS=db).
--
-- Every process that publishes an event also writes it here; every process
-- tails the table and hands rows of OTHER processes to its own subscribers.
-- Rows live about ten minutes (the publishers trim them). The table is empty
-- and untouched when events stay in memory.
CREATE TABLE bus_events (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    topic      TEXT    NOT NULL,
    type       TEXT    NOT NULL,
    data       TEXT    NOT NULL,
    origin     TEXT    NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX bus_events_created ON bus_events (created_at);
