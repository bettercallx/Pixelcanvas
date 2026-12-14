```mermaid
sequenceDiagram
    participant B as Browser
    participant S as Server
    participant R as Redis
    participant O as Other browsers

    B->>S: POST /api/chunks {cx:1, cy:0}
    S->>R: policy: any neighbor open?
    alt not adjacent
        S-->>B: 403
    end
    S->>R: WATCH, check lock / open / count
    S->>R: MULTI: SET white chunk, SADD chunks, XADD chunk_added, EXEC
    alt full / already open / rollback
        S-->>B: 507 / 409 / error
    end
    S->>R: PUBLISH chunk_added
    R-->>S: to every server
    S-->>B: chunk_added
    S-->>O: chunk_added
    Note over B,O: addChunk → GET /api/chunk/1/0
```