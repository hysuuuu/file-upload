# Upload Lifecycle State Machine

This diagram illustrates the state transitions for the upload session, including the failure modes and edge case defenses we established in our architecture design.

```mermaid
stateDiagram-v2
    %% File Upload Session State Machine
    [*] --> Pending : POST /initiate\n(Create Session & Save File Fingerprint)

    %% Chunk Uploading Loop
    Pending --> Pending : PUT /part\n(S3 MD5 Check passes -> Save ChunkState)
    Pending --> Pending : PUT /part\n(S3 MD5 Check fails -> Rejected, Client Retries)
    
    %% Resuming
    Pending --> Pending : GET /status\n(Fingerprint Match -> Return Chunk List)
    
    %% Failure Modes leading to Abort
    Pending --> Aborted : GET /status\n(Fingerprint Mismatch -> File Modified Offline)
    Pending --> Aborted : S3 Bucket Lifecycle TTL Exceeded\n(Orphaned Chunks Cleaned)

    %% Completion Phase
    Pending --> Completion_Check : POST /complete\n(Verify DB Chunks & Call S3)
    
    state Completion_Check <<choice>>
    Completion_Check --> Completed : S3 Complete OK +\nHeadObject Verify OK
    Completion_Check --> Pending : S3 Error (e.g., 200-but-error)\nClient can retry
    
    %% Post-Completion AI processing
    Completed --> AI_Worker : Push SessionID to Redis
    
    state AI_Worker {
        [*] --> AI_Processing : DB AIStatus=processing
        AI_Processing --> AI_Completed : Gemini Success
        AI_Processing --> AI_Failed : Gemini Error / Network Issue
    }
    
    Aborted --> [*]
```

## Key Defenses Visualized
1. **Delegated S3 Hashing:** The `PUT /part` transitions highlight that the MD5 check is handled by S3 before the backend saves the `ChunkState` to the database.
2. **File Fingerprinting:** The `GET /status` transition shows how a fingerprint mismatch immediately routes the session to the `Aborted` state.
3. **200-but-error Mitigation:** The `Completion_Check` choice node explicitly requires both the S3 Complete API to succeed *and* the `HeadObject` verification to pass before moving to `Completed`.
4. **Thin Payloads:** Once `Completed`, only the `SessionID` is passed to the AI Worker state machine.
