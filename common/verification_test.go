package common

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAccountEmailAtomicConsumption(t *testing.T) {
	const email = "single@example.test"
	for _, purpose := range []string{EmailVerificationPurpose, PasswordResetPurpose, "bind:123:"} {
		RegisterVerificationCodeWithKey(email, "old", purpose)
		RegisterVerificationCodeWithKey(email, "new", purpose)
		require.False(t, ConsumeCodeWithKey(email, "old", purpose))
		require.False(t, ConsumeCodeWithKey(email, "new", "bind:124:"))
		var wins atomic.Int32
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 32 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if ConsumeCodeWithKey(email, "new", purpose) {
					wins.Add(1)
				}
			}()
		}
		close(start)
		wg.Wait()
		require.Equal(t, int32(1), wins.Load())
		require.False(t, VerifyCodeWithKey(email, "new", purpose))
	}
	minutes := VerificationValidMinutes
	defer func() { VerificationValidMinutes = minutes }()
	VerificationValidMinutes = 0
	RegisterVerificationCodeWithKey(email, "expired", PasswordResetPurpose)
	require.False(t, ConsumeCodeWithKey(email, "expired", PasswordResetPurpose))
	VerificationValidMinutes = minutes
	require.False(t, VerifyCodeWithKey(email, "expired", PasswordResetPurpose))
}
