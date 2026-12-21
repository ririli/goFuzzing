package fuzzer

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"sync"
	"time"
	"toolkit/internal/aftergo"
	"toolkit/internal/inference"
	"toolkit/internal/oporder"
	"toolkit/pkg/feedback"
	"toolkit/pkg/testgroup"
)

type Executor struct {
}

type Output struct {
	Err   error
	O     string
	Trace string
	Time  time.Duration

	started     bool
	termination processTermination
}

type processTermination uint8

const (
	processExited processTermination = iota
	processTimedOut
	processCanceled
)

var errExecutionTimeout = errors.New("execution timed out")

type Input struct {
	disabledRules  inference.Disabled
	cmd            string
	args           []string
	timeout        int
	recovertimeout int
	groupMembers   string
	groupCheck     bool
	groupRepeat    int
	spawnTrace     bool
	pairInput      *PairInput
	tryOpPair      *feedback.InputOpPair
}

// 复用缓冲区的全局池（按需调整初始容量）
var bufferPool = sync.Pool{
	New: func() interface{} {
		return bytes.NewBuffer(make([]byte, 0, 4096)) // 初始容量 4KB
	},
}

// This is a retention limit only; execution output remains unbounded.
const maxPooledOutputCapacity = 1 << 20

func recycleOutputBuffer(buffer *bytes.Buffer) {
	if buffer.Cap() <= maxPooledOutputCapacity {
		buffer.Reset()
		bufferPool.Put(buffer)
	}
}

func (e *Executor) Run(in Input) Output {
	return e.RunContext(context.Background(), in)
}

// Keep large JSON batches out of the per-environment-string exec limit.
// The parent owns the file even if the child cannot start or gets killed.
const inlineBatchBytes = 24 << 10

func writeBatchFile(data string) (string, error) {
	f, err := os.CreateTemp("", "gopie-batch-*.json")
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// RunContext ties each child process to the lifetime of its fuzzing session.
func (e *Executor) RunContext(parent context.Context, in Input) Output {
	// 1. 从池中获取缓冲区（用于小数据场景）
	stdoutBuf := bufferPool.Get().(*bytes.Buffer)
	stderrBuf := bufferPool.Get().(*bytes.Buffer)
	defer func() {
		recycleOutputBuffer(stdoutBuf)
		recycleOutputBuffer(stderrBuf)
	}()

	// 2. 创建上下文：timeout<=0 表示不限单次执行时长
	ctx := parent
	var cancel context.CancelFunc
	if in.timeout > 0 {
		ctx, cancel = context.WithTimeoutCause(ctx, time.Duration(in.timeout)*time.Second, errExecutionTimeout)
	} else {
		cancel = func() {}
	}
	defer cancel()

	// 3. 执行命令并绑定上下文
	args := in.args
	repeat := ""
	if in.groupRepeat > 1 {
		repeat = strconv.Itoa(in.groupRepeat)
		if !in.groupCheck {
			args = append(append([]string(nil), args...), "-test.count="+repeat)
		}
	}
	command := exec.CommandContext(ctx, in.cmd, args...)
	termination := processExited
	if kill := command.Cancel; kill != nil {
		command.Cancel = func() error {
			// The first deadline to cancel ctx fixes the cause, even if the
			// other deadline expires before Wait returns.
			cause := context.Cause(ctx)
			if err := kill(); err != nil {
				return err
			}
			termination = processCanceled
			if cause == errExecutionTimeout {
				termination = processTimedOut
			}
			return nil
		}
	}
	// Bound draining if a descendant inherits the output handles.
	command.WaitDelay = time.Second

	var strPair string
	if in.pairInput != nil && !in.pairInput.IsEmpty() {
		strPair = "Input=" + in.pairInput.ToString()
	} else {
		strPair = "Input="
	}
	strOpPair, opWaits := "InputOp=", ""
	if repeat == "" && in.tryOpPair != nil {
		if len(in.tryOpPair.Targets) > 0 {
			opWaits = oporder.Encode(in.tryOpPair.Targets)
		} else {
			strOpPair += in.tryOpPair.ToString()
		}
	}
	if repeat != "" {
		strPair = "Input="
	}
	instancePairs, spawnTrace := "", "0"
	if repeat == "" {
		if in.pairInput != nil && !in.pairInput.Batch.Empty() {
			instancePairs = in.pairInput.Batch.String()
		}
		if in.spawnTrace {
			spawnTrace = "1"
		}
	}
	var batchFile string
	if len(instancePairs) > inlineBatchBytes {
		path, err := writeBatchFile(instancePairs)
		if err != nil {
			return Output{Err: fmt.Errorf("write scheduling batch: %w", err)}
		}
		defer os.Remove(path)
		batchFile, instancePairs = path, ""
	}
	groupCheck := ""
	if in.groupCheck {
		groupCheck = "1"
	}
	command.Env = append(os.Environ(), strPair, strOpPair,
		oporder.InputEnv+"="+opWaits,
		aftergo.BatchEnv+"="+instancePairs, aftergo.BatchFileEnv+"="+batchFile,
		aftergo.InputEnv+"=", aftergo.EntryInputEnv+"=", aftergo.TraceEnv+"="+spawnTrace,
		inference.EnvDisabled+"="+in.disabledRules.String(),
		testgroup.EnvMembers+"="+in.groupMembers, testgroup.EnvCheck+"="+groupCheck, testgroup.EnvRepeat+"="+repeat)
	if in.timeout != 0 {
		command.Env = append(command.Env, fmt.Sprintf("TIMEOUT=%v", in.timeout))
	}
	if in.recovertimeout != 0 {
		command.Env = append(command.Env, fmt.Sprintf("RECOVER_TIMEOUT=%v", in.recovertimeout))
	}
	if repeat != "" || !in.pairInput.IsEmpty() {
		command.Env = append(command.Env, "RECORD_STACK=1", "SCHED_DEBUG=1")
	} else if spawnTrace == "1" {
		command.Env = append(command.Env, "RECORD_STACK=0")
	}
	// Let os/exec drain both streams before Wait returns. Scanner's default
	// token limit and Run with externally read pipes can lose oracle reports.
	command.Stdout = stdoutBuf
	command.Stderr = stderrBuf

	// 6. 启动命令并等待结束
	start := time.Now()
	err := command.Start()
	started := err == nil
	if started {
		err = command.Wait()
	}

	// A successful Kill call can race with the child exiting on its own.
	// Windows represents Kill as a nonzero exit code, rather than a signal.
	if state := command.ProcessState; termination != processExited && state != nil &&
		(state.Success() || runtime.GOOS != "windows" && state.Exited()) {
		termination = processExited
	}

	// 8. 如果执行因超时被杀，追加标记
	if termination == processTimedOut {
		if output := stdoutBuf.Bytes(); len(output) > 0 && output[len(output)-1] != '\n' {
			stdoutBuf.WriteByte('\n')
		}
		fmt.Fprintf(stdoutBuf, "{TIMEOUT_EXEC} execution timed out after %ds\n", in.timeout)
	}

	stdoutContent := stdoutBuf.String()
	stderrContent := stderrBuf.String()
	return Output{
		Err:         err,
		O:           stdoutContent,
		Trace:       stderrContent,
		Time:        time.Since(start),
		started:     started,
		termination: termination,
	}
}

func testProcessAborted(err error) bool {
	if err == nil {
		return false
	}
	var exit *exec.ExitError
	// testing.M.Run returns 1 for test failures and race reports. An
	// unhandled panic or an external kill interrupts the normal test exit.
	return !errors.As(err, &exit) || exit.ExitCode() != 1
}
