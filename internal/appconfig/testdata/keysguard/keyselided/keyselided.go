package appconfig

// elidedKeys rebuilds Keys outside LoadKeys as an elided, positional element
// of a []*Keys: the inner literal's recorded type is *Keys, not Keys, and it
// names no field.
func elidedKeys(k Keys) []*Keys { return []*Keys{{k.P256(), nil, nil}} }
