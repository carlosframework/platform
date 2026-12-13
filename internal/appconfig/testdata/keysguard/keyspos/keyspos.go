package appconfig

// posKeys rebuilds Keys outside LoadKeys with a positional literal: no field
// is named, so only the literal itself can be found.
func posKeys(k Keys) Keys { return Keys{k.P256(), nil, nil} }
