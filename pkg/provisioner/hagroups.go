package provisioner

import (
	"errors"

	clusterv1 "sigs.k8s.io/cluster-api/api/core/v1beta2"
)

const ccmVariable = "ccm"

type CCM struct {
	HAGroups bool `json:"haGroups,omitempty"`
}

func ccmOf(cluster *clusterv1.Cluster) (CCM, error) {
	c, _, err := optionalVariable[CCM](cluster, ccmVariable)
	return c, err
}

func sysAudit(cluster *clusterv1.Cluster, group string) (bool, string, error) {
	ccm, err := ccmOf(cluster)
	switch {
	case err != nil || !ccm.HAGroups:
		return false, "", err
	case group == "":
		return false, "clusters may not hold Sys.Audit on /. Ask an administrator to allow it", nil
	}
	return true, "", nil
}

func (h *Hooks) checkSysAudit(cluster *clusterv1.Cluster) error {
	_, refused, err := sysAudit(cluster, h.SysAuditGroup)
	if err != nil {
		return err
	}
	if refused != "" {
		return errors.New(refused)
	}
	return nil
}
