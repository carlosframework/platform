//go:build !linux

package host

import "github.com/carlosframework/platform/internal/hostbox"

func newProductionStopKernel(hostbox.StopKernelJournalReader, map[string]string, ...bool) StopKernelVerifier {
	return nil
}
