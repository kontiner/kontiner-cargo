package application

import (
	"crypto/sha256"
	"fmt"
)

// networkGroup names the environment in Kontiner, which lets the Boxes of a
// group reach each other. Names can have hyphens in them, so joining two would
// not tell shop-eu/web and shop/eu-web apart.
func (e Environment) networkGroup() string {
	return fmt.Sprintf("env-%x", sha256.Sum256([]byte(e.Project+"/"+e.Name)))[:20]
}

// internalURL is where the other applications of the environment reach this
// one. It is the port of the application and not of the Service: Kontiner
// connects other Boxes to the instances.
func (a Application) internalURL() string {
	return fmt.Sprintf("http://%s.%s.kontiner.internal:%d", web, a.box, a.Port)
}
