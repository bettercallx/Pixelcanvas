```mermaid
sequenceDiagram
    participant B as Browser
    participant S as Server
    participant R as Redis

    B->>S: GET /api/config
    S-->>B: {chunk_size: 16}
    B->>S: WS /ws (connect first)
    Note over B: events now arrive,<br/>queued in pending until chunk loads
    B->>S: GET /api/chunks
    S->>R: SMEMBERS canvas:v{N}:chunks
    S-->>B: [{0,0},{1,0}]
    par each chunk
        B->>S: GET /api/chunk/cx/cy
        S->>R: Lua: GET chunk bytes + GET canvas:seq (atomic)
        S-->>B: RGB bytes + X-Canvas-Seq: 100
    end
    Note over B: draw bytes, baseSeq = 100<br/>replay pending: skip seq ≤ 100, apply the rest

    Note over B,S: connection lost
    B-->>B: retry after 1s, 2s, 4s … max 10s
    B->>S: WS /ws (reconnect)
    Note over B: reload all chunks (Pub/Sub missed events are gone)
```