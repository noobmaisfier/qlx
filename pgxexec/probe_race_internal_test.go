package pgxexec

import (
	"fmt"
	"reflect"
	"sync"
	"testing"
)

// newProbePgMap must be complete before it is shared: pgtype's TypeForValue
// builds its reflect index lazily with plain map writes. Concurrent callers of
// the published Map (and of a fresh OnceValue over the same builder) must not
// race on it: run this with -race.
func TestProbeMapIsBuiltBeforeUse(t *testing.T) {
	const workers = 16
	once := sync.OnceValue(newProbePgMap)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// A distinct struct type per worker makes the reflect index
			// lookup miss, the path that used to write into the map.
			et := reflect.StructOf([]reflect.StructField{{
				Name: "F",
				Type: reflect.TypeFor[int](),
				Tag:  reflect.StructTag(fmt.Sprintf(`json:"f%d"`, i)),
			}})
			<-start
			for range 50 {
				once().TypeForValue(reflect.New(et).Elem().Interface())
				elementHasRegisteredPgType(reflect.TypeFor[int32]())
			}
		}()
	}
	close(start)
	wg.Wait()
}
