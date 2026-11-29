package cli

import (
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// agentArg as the first argument makes the test binary a test agent: a
// command for git local run that takes the remaining arguments as steps.
//
//	append:REL=TEXT  append a line to REL (relative to the working directory)
//	expect:REL=TEXT  exit 91 unless REL holds TEXT
//	waitfor:ABS=TEXT wait up to 2 minutes for ABS to hold TEXT, else exit 90
//	touch:ABS        create ABS
//	trap:ABS         catch SIGINT and SIGTERM, create ABS, wait for one,
//	                 write its name to ABS.sig and ignore both from then on
//	count:ABS        catch SIGINT and SIGTERM, create ABS, wait for one, count
//	                 those that arrive within 2 seconds of it, write the count
//	                 to ABS.count and ignore both from then on
//	sleep:DURATION   sleep
//	kill             kill this process
//	exit:N           exit with N
const agentArg = "gitlocal-test-agent"

func runAgent(steps []string) int {
	for _, step := range steps {
		verb, arg, _ := strings.Cut(step, ":")
		path, text, _ := strings.Cut(arg, "=")
		switch verb {
		case "append":
			f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
			if err == nil {
				_, err = fmt.Fprintln(f, text)
				if closeErr := f.Close(); err == nil {
					err = closeErr
				}
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, "agent:", err)
				return 92
			}
		case "expect":
			if data, err := os.ReadFile(path); err != nil || !strings.Contains(string(data), text) {
				fmt.Fprintf(os.Stderr, "agent: %s does not hold %q: %q %v\n", path, text, data, err)
				return 91
			}
		case "waitfor":
			deadline := time.Now().Add(2 * time.Minute)
			for {
				if data, err := os.ReadFile(path); err == nil && strings.Contains(string(data), text) {
					break
				}
				if time.Now().After(deadline) {
					fmt.Fprintf(os.Stderr, "agent: %s never held %q\n", path, text)
					return 90
				}
				time.Sleep(20 * time.Millisecond)
			}
		case "touch":
			if err := os.WriteFile(arg, nil, 0600); err != nil {
				return 92
			}
		case "trap":
			caught := make(chan os.Signal, 1)
			signal.Notify(caught, os.Interrupt, syscall.SIGTERM)
			if err := os.WriteFile(arg, nil, 0600); err != nil {
				return 92
			}
			sig := <-caught
			signal.Ignore(os.Interrupt, syscall.SIGTERM)
			if err := os.WriteFile(arg+".sig", []byte(sig.String()), 0600); err != nil {
				return 92
			}
		case "count":
			caught := make(chan os.Signal, 16)
			signal.Notify(caught, os.Interrupt, syscall.SIGTERM)
			if err := os.WriteFile(arg, nil, 0600); err != nil {
				return 92
			}
			<-caught
			n := 1
			for window := time.After(2 * time.Second); ; {
				select {
				case <-caught:
					n++
					continue
				case <-window:
				}
				break
			}
			signal.Ignore(os.Interrupt, syscall.SIGTERM)
			if err := os.WriteFile(arg+".count", []byte(strconv.Itoa(n)), 0600); err != nil {
				return 92
			}
		case "sleep":
			d, err := time.ParseDuration(arg)
			if err != nil {
				return 93
			}
			time.Sleep(d)
		case "kill":
			p, _ := os.FindProcess(os.Getpid())
			_ = p.Kill()
			time.Sleep(time.Minute)
		case "exit":
			n, err := strconv.Atoi(arg)
			if err != nil {
				return 93
			}
			return n
		default:
			fmt.Fprintln(os.Stderr, "agent: unknown step", step)
			return 94
		}
	}
	return 0
}

// agentCommand is the command line that runs a test agent with steps.
func agentCommand(steps ...string) []string {
	return append([]string{"--", testBinary, agentArg}, steps...)
}
