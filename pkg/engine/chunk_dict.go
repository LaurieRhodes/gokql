package engine

// chunk_dict.go — decode an extent's string dictionary once per scan.
//
// A dictionary-encoded string column too large for the shared
// dictionary (sharedDictCap distinct values) is stored with one
// dictionary per extent, and the vortex scan hands every chunk of the
// extent the same values array (one *vortex.Array, cached on the scan
// column). Decoding it per chunk turned a 1,500-chunk scan of a column
// with 180,000 distinct values into 270 million string allocations.
// The decoded values are memoised here by that array's identity: the
// cache holds the array, so its address cannot be reused while the
// entry exists, and the bytes behind it are never modified.

import (
	"encoding/binary"
	"fmt"
	"sync"

	vortex "github.com/LaurieRhodes/vortex-go"
	"github.com/LaurieRhodes/vortex-go/encoding"
)

// chunkDictMinValues is the dictionary size from which memoising pays;
// smaller dictionaries decode cheaply per chunk.
const chunkDictMinValues = 1024

// chunkDictEntries bounds the cache; each entry pins one decoded
// dictionary and its source array.
const chunkDictEntries = 16

type chunkDictCache struct {
	mu      sync.Mutex
	entries map[*vortex.Array][]string
	order   []*vortex.Array
}

// parts returns a dictionary-encoded string array's codes and values,
// decoding the values once per values array. ok is false when the
// array is not a dictionary of strings, or its dictionary is small;
// the caller then decodes it as before.
func (c *chunkDictCache) parts(arr *vortex.Array) (codes []int, values []string, ok bool, err error) {
	if c == nil || arr == nil || arr.DType == nil ||
		(arr.DType.Kind != vortex.DTypeUtf8 && arr.DType.Kind != vortex.DTypeBinary) ||
		len(arr.Buffers) != 0 || len(arr.Children) != 2 {
		return nil, nil, false, nil
	}
	valsArr := arr.Children[1]
	if valsArr == nil || valsArr.Length < chunkDictMinValues {
		return nil, nil, false, nil
	}
	c.mu.Lock()
	values, hit := c.entries[valsArr]
	c.mu.Unlock()
	if !hit {
		if values, err = encoding.StringValuesArena(valsArr); err != nil {
			return nil, nil, false, fmt.Errorf("dict string values: %w", err)
		}
		c.mu.Lock()
		if c.entries == nil {
			c.entries = map[*vortex.Array][]string{}
		}
		if _, dup := c.entries[valsArr]; !dup {
			if len(c.order) >= chunkDictEntries {
				delete(c.entries, c.order[0])
				c.order = c.order[1:]
			}
			c.entries[valsArr] = values
			c.order = append(c.order, valsArr)
		}
		c.mu.Unlock()
	}
	codes, err = dictCodes(arr.Children[0], len(values))
	if err != nil {
		return nil, nil, false, err
	}
	return codes, values, true, nil
}

// dictCodes reads a buffered unsigned codes array, as vortex-go's
// DictStringParts does, checking every code against the dictionary.
func dictCodes(arr *vortex.Array, nValues int) ([]int, error) {
	if arr == nil || arr.DType == nil || arr.DType.Kind != vortex.DTypePrimitive || len(arr.Buffers) == 0 {
		return nil, fmt.Errorf("dict codes: not a buffered primitive array")
	}
	buf, n := arr.Buffers[0], arr.Length
	codes := make([]int, n)
	var width int
	switch arr.DType.PType {
	case vortex.PTypeU8:
		width = 1
	case vortex.PTypeU16:
		width = 2
	case vortex.PTypeU32:
		width = 4
	case vortex.PTypeU64:
		width = 8
	default:
		return nil, fmt.Errorf("dict codes: unsupported PType %v", arr.DType.PType)
	}
	if len(buf) < n*width {
		return nil, fmt.Errorf("dict codes: buffer of %d bytes for %d codes", len(buf), n)
	}
	for i := 0; i < n; i++ {
		var v uint64
		switch width {
		case 1:
			v = uint64(buf[i])
		case 2:
			v = uint64(binary.LittleEndian.Uint16(buf[i*2:]))
		case 4:
			v = uint64(binary.LittleEndian.Uint32(buf[i*4:]))
		default:
			v = binary.LittleEndian.Uint64(buf[i*8:])
		}
		if v >= uint64(nValues) {
			return nil, fmt.Errorf("dict code[%d]=%d exceeds dictionary size %d", i, v, nValues)
		}
		codes[i] = int(v)
	}
	return codes, nil
}
