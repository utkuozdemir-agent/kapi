package config

import (
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/go-viper/mapstructure/v2"
)

// ByteSize is an amount of memory in bytes. 0 means not configured.
type ByteSize int64

var byteUnits = []struct {
	suffix string
	factor float64
}{
	{"kib", 1 << 10},
	{"mib", 1 << 20},
	{"gib", 1 << 30},
	{"tib", 1 << 40},
	{"kb", 1e3},
	{"mb", 1e6},
	{"gb", 1e9},
	{"tb", 1e12},
	{"b", 1},
}

// ParseByteSize parses an amount of memory such as "104GB", "57.1GiB", or a plain number of bytes.
func ParseByteSize(raw string) (ByteSize, error) {
	num, factor := strings.ToLower(strings.TrimSpace(raw)), 1.0
	for _, u := range byteUnits {
		if before, ok := strings.CutSuffix(num, u.suffix); ok {
			num, factor = strings.TrimSpace(before), u.factor

			break
		}
	}

	n, err := strconv.ParseFloat(num, 64)
	if err != nil || math.IsNaN(n) || n <= 0 || n*factor >= math.MaxInt64 {
		return 0, fmt.Errorf("invalid memory size %q, use for example \"64GB\" or \"64GiB\"", raw)
	}

	return ByteSize(n * factor), nil
}

func stringToByteSizeHook() mapstructure.DecodeHookFuncType {
	sizeType := reflect.TypeFor[ByteSize]()

	return func(from, to reflect.Type, data any) (any, error) {
		if to != sizeType || from == sizeType {
			return data, nil
		}

		return ParseByteSize(fmt.Sprint(data))
	}
}
