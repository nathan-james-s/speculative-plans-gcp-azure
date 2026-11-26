package wire

// Each cloud package registers its factory from an init function.
import (
	_ "github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/azure"
	_ "github.com/nathan-james-s/speculative-plans-gcp-azure/internal/cloud/gcp"
)
