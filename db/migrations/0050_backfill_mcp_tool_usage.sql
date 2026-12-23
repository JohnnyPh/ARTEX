-- MCP calls made before MCP tools were metered under their real inner names
-- exist only as ExecuteExtraTool activity. Backfill those calls once so the MCP
-- usage cards and aggregate tool-call counts start from the existing history.
WITH wrapped AS (
    SELECT a.created_at,
           a.exploration_id,
           a.node_id,
           a.worker,
           t.id AS task_id,
           -- summary is deliberately truncated to 200 bytes; detail retains the
           -- full input. MCP tool names are generated identifiers, so extract
           -- the JSON string directly instead of making the upgrade depend on
           -- every historical input being castable JSON.
           substring(a.detail FROM '"tool_name"[[:space:]]*:[[:space:]]*"([^"]+)"') AS tool_key
      FROM activity a
      JOIN tasks t ON t.exploration_id=a.exploration_id
     WHERE a.kind='tool_use'
       AND a.tool='ExecuteExtraTool'
), mcp_calls AS (
    SELECT created_at,
           tool_key,
           CASE
             WHEN worker LIKE 'work#%' THEN 'worker'
             WHEN worker IN ('planner','mainagent','reporter','retester','pentest','goals','auto') THEN worker
             ELSE NULL
           END AS agent_key,
           task_id,
           exploration_id,
           node_id AS intent_id
      FROM wrapped
     WHERE tool_key LIKE 'mcp\_\_%' ESCAPE '\'
)
INSERT INTO tool_usage(ts,tool_key,agent_key,task_id,exploration_id,intent_id)
SELECT created_at,tool_key,agent_key,task_id,exploration_id,intent_id
  FROM mcp_calls
 WHERE tool_key IS NOT NULL AND tool_key <> '';
