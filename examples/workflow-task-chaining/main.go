/*
Copyright 2026 The Dapr Authors
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/dapr/durabletask-go/workflow"
	"github.com/dapr/go-sdk/client"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	r := workflow.NewRegistry()

	if err := r.AddWorkflow(TaskChainingWorkflow); err != nil {
		return fmt.Errorf("failed to register workflow: %w", err)
	}
	for _, activity := range []workflow.Activity{AddTen, Double, Square} {
		if err := r.AddActivity(activity); err != nil {
			return fmt.Errorf("failed to register activity: %w", err)
		}
	}
	fmt.Println("Workflow and activities registered")

	wclient, err := client.NewWorkflowClient()
	if err != nil {
		return fmt.Errorf("failed to create workflow client: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	if err = wclient.StartWorker(ctx, r); err != nil {
		return fmt.Errorf("failed to start worker: %w", err)
	}

	id, err := wclient.ScheduleWorkflow(ctx, "TaskChainingWorkflow", workflow.WithInput(5))
	if err != nil {
		return fmt.Errorf("failed to schedule workflow: %w", err)
	}

	metadata, err := wclient.WaitForWorkflowCompletion(ctx, id, workflow.WithFetchPayloads(true))
	if err != nil {
		return fmt.Errorf("failed to wait for workflow: %w", err)
	}
	fmt.Printf("workflow status: %s\n", metadata.String())
	if metadata.RuntimeStatus != workflow.StatusCompleted {
		return fmt.Errorf("workflow did not complete: %s", metadata.FailureDetails.GetErrorMessage())
	}
	fmt.Printf("workflow output: %s\n", metadata.Output.GetValue())

	if err = wclient.PurgeWorkflowState(ctx, id); err != nil {
		return fmt.Errorf("failed to purge workflow: %w", err)
	}
	fmt.Println("workflow purged")

	return nil
}

// TaskChainingWorkflow runs three activities in sequence, passing the output of
// each one as the input of the next. If a step fails, the later steps don't run.
func TaskChainingWorkflow(ctx *workflow.WorkflowContext) (any, error) {
	var input int
	if err := ctx.GetInput(&input); err != nil {
		return nil, err
	}

	var sum int
	if err := ctx.CallActivity(AddTen, workflow.WithActivityInput(input)).Await(&sum); err != nil {
		return nil, fmt.Errorf("add ten: %w", err)
	}

	var doubled int
	if err := ctx.CallActivity(Double, workflow.WithActivityInput(sum)).Await(&doubled); err != nil {
		return nil, fmt.Errorf("double: %w", err)
	}

	var squared int
	if err := ctx.CallActivity(Square, workflow.WithActivityInput(doubled)).Await(&squared); err != nil {
		return nil, fmt.Errorf("square: %w", err)
	}

	return squared, nil
}

func AddTen(ctx workflow.ActivityContext) (any, error) {
	var input int
	if err := ctx.GetInput(&input); err != nil {
		return nil, err
	}
	result := input + 10
	fmt.Printf("AddTen: %d -> %d\n", input, result)
	return result, nil
}

func Double(ctx workflow.ActivityContext) (any, error) {
	var input int
	if err := ctx.GetInput(&input); err != nil {
		return nil, err
	}
	result := input * 2
	fmt.Printf("Double: %d -> %d\n", input, result)
	return result, nil
}

func Square(ctx workflow.ActivityContext) (any, error) {
	var input int
	if err := ctx.GetInput(&input); err != nil {
		return nil, err
	}
	result := input * input
	fmt.Printf("Square: %d -> %d\n", input, result)
	return result, nil
}
