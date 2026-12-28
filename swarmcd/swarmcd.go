package swarmcd

import (
	"fmt"
	"sync"
	"time"
)

var stackStatus = map[string]*StackStatus{}
var stacks []*swarmStack

func Run() {
	logger.Info("starting SwarmCD")
	for {
		logger.Info("starting update loop")
		var waitGroup sync.WaitGroup
		jobs := make(chan stackJob, len(stacks))

		// Start worker pool
		logger.Debug(fmt.Sprintf("worker count: %d", config.Concurrency))
		for range config.Concurrency {
			go worker(jobs, &waitGroup)
		}

		// Values repos once per round, before the workers: stacks sharing
		// one then run in parallel and read the same snapshot
		snapshots := fetchValues(stacks)

		// Send stacks to workers
		for _, swarmStack := range stacks {
			logger.Debug(fmt.Sprintf("Queueing stack %s for update", swarmStack.name))
			waitGroup.Add(1)
			job := stackJob{stack: swarmStack}
			if source, ok := swarmStack.valuesSource(); ok {
				job.values = snapshots[source]
			}
			jobs <- job
		}
		close(jobs)

		// Wait for all workers to complete
		waitGroup.Wait()

		logger.Info("waiting for the update interval")
		time.Sleep(time.Duration(config.UpdateInterval) * time.Second)
	}
}

// stackJob is one stack to update with this round's values snapshot
type stackJob struct {
	stack  *swarmStack
	values *valuesSnapshot
}

func worker(jobs <-chan stackJob, waitGroup *sync.WaitGroup) {
	for job := range jobs {
		updateStackThread(job.stack, job.values)
		waitGroup.Done()
	}
}

// updateStackThread locks only the stack's own repo; the values repo was
// read before the workers started
func updateStackThread(swarmStack *swarmStack, values *valuesSnapshot) {
	repoLock := swarmStack.repo.lock
	repoLock.Lock()
	defer repoLock.Unlock()

	logger.Debug(fmt.Sprintf("%s checking if stack needs to be updated", swarmStack.name))
	revision, deployed, err := swarmStack.updateStack(values)
	metrics.recordCheck(swarmStack.name, deployed, revision, err, time.Now())
	if err != nil {
		stackStatus[swarmStack.name].Error = err.Error()
		logger.Error(err.Error())
		return
	}

	stackStatus[swarmStack.name].Error = ""
	stackStatus[swarmStack.name].Revision = revision
	logger.Info(fmt.Sprintf("%s stack updates check done", swarmStack.name))
}

func GetStackStatus() map[string]*StackStatus {
	return stackStatus
}
