//go:build integration && windows

package integration

import (
	"errors"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// EndsChildrenItself is true since envtest stops the API server and etcd with SIGTERM, which Windows
// cannot send, so a job object ends them.
const EndsChildrenItself = true

const endMillis = 30_000

var job windows.Handle

func OwnChildren() error {
	h, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return fmt.Errorf("job object: %w", err)
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE},
	}
	if _, err := windows.SetInformationJobObject(h, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil { //nolint:gosec // the Win32 call takes the structure by address
		return fmt.Errorf("job object limits: %w", err)
	}
	if err := windows.AssignProcessToJobObject(h, windows.CurrentProcess()); err != nil {
		return fmt.Errorf("joining the job object: %w", err)
	}
	job = h
	return nil
}

type processList struct {
	assigned, listed uint32
	ids              [64]uintptr
}

func EndChildren() error {
	var list processList
	if err := windows.QueryInformationJobObject(job, windows.JobObjectBasicProcessIdList, uintptr(unsafe.Pointer(&list)), uint32(unsafe.Sizeof(list)), nil); err != nil { //nolint:gosec // the Win32 call fills the structure by address
		return fmt.Errorf("listing the job's processes: %w", err)
	}
	self := windows.GetCurrentProcessId()
	var errs []error
	for _, wide := range list.ids[:list.listed] {
		id := uint32(wide) //nolint:gosec // process IDs are DWORDs, which the list widens to ULONG_PTR
		if id == self {
			continue
		}
		h, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, id)
		if err != nil {
			continue
		}
		if err := windows.TerminateProcess(h, 1); err != nil && !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			errs = append(errs, fmt.Errorf("ending process %d: %w", id, err))
		} else if ev, err := windows.WaitForSingleObject(h, endMillis); err != nil {
			errs = append(errs, fmt.Errorf("waiting for process %d: %w", id, err))
		} else if ev != windows.WAIT_OBJECT_0 {
			errs = append(errs, fmt.Errorf("process %d did not end within %d ms", id, endMillis))
		}
		_ = windows.CloseHandle(h)
	}
	return errors.Join(errs...)
}
