package jsonwire

// ExceedsDepth counts nested arrays and objects, including in a partial JSON value.
func ExceedsDepth[T ~string | ~[]byte](raw T, limit int) bool {
	depth := 0
	var quoted, escaped bool
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if quoted {
			switch {
			case escaped:
				escaped = false
			case b == '\\':
				escaped = true
			case b == '"':
				quoted = false
			}
			continue
		}
		switch b {
		case '"':
			quoted = true
		case '{', '[':
			depth++
			if depth > limit {
				return true
			}
		case '}', ']':
			if depth > 0 {
				depth--
			}
		}
	}
	return false
}
