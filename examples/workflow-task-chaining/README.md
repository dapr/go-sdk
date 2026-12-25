# Dapr Task Chaining Workflow Example with go-sdk

In the task chaining pattern, a workflow runs its steps in order and passes the
output of each step to the next one. This example starts with the number 5 and
chains three activities:

1. `AddTen`: 5 -> 15
2. `Double`: 15 -> 30
3. `Square`: 30 -> 900

Dapr saves the result of each completed activity. If the application restarts
partway through, the workflow continues from the last completed step instead of
starting again. A step that was interrupted runs again, so activities should be
idempotent.

## Step

### Prepare

- Dapr installed

### Run Workflow

<!-- STEP
name: Run Workflow
output_match_mode: substring
expected_stdout_lines:
  - 'Workflow and activities registered'
  - 'AddTen: 5 -> 15'
  - 'Double: 15 -> 30'
  - 'Square: 30 -> 900'
  - 'workflow status: COMPLETED'
  - 'workflow output: 900'
  - 'workflow purged'

timeout_seconds: 90
-->

```bash
dapr run --app-id workflow-task-chaining \
         --dapr-grpc-port 50001 \
         --resources-path ./config \
         -- go run ./main.go
```

<!-- END_STEP -->

## Result

```
  - 'Workflow and activities registered'
  - 'AddTen: 5 -> 15'
  - 'Double: 15 -> 30'
  - 'Square: 30 -> 900'
  - 'workflow status: COMPLETED'
  - 'workflow output: 900'
  - 'workflow purged'
```
