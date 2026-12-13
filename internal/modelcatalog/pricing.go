package modelcatalog

// priceSource names where a selection candidate's price came from, for the
// refresh log and the admin selector views; candidatePrice (catalog.go) sets
// it. Catalog entries carry no source: Rate prices from the gateway alone.
type priceSource string

const (
	priceSourceGateway priceSource = "gateway"
	priceSourceAA      priceSource = "aa"
	priceSourceNone    priceSource = "none"
)
