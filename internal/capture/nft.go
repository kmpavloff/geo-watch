package capture

import (
	"errors"
	"fmt"

	"github.com/google/nftables"
	"github.com/google/nftables/expr"
)

// Имена таблицы/цепочки nftables, через которые geo-watch включает conntrack.
const (
	nftTable = "geo_watch"
	nftChain = "ct_enable"
)

// EnsureConntrack добивается, чтобы ядро действительно вело таблицу conntrack
// в текущем сетевом пространстве имён.
//
// Ядро регистрирует conntrack-хуки «по требованию» — только когда появляется
// пользователь conntrack (stateful-правило фаервола, NAT, Docker). На чистой
// машине без правил таблица пуста, и событий NFNLGRP_CONNTRACK_NEW не бывает.
// Мы добавляем ничем не приметное правило «ct mark set 0» в собственной
// таблице: mark сбрасывается в значение по умолчанию до всех остальных цепочек
// (priority -400), на трафик это не влияет. Нужен CAP_NET_ADMIN.
//
// Возвращается true, если таблица была создана нами (и её можно удалить
// при остановке через ReleaseConntrack).
func EnsureConntrack() (created bool, err error) {
	c := &nftables.Conn{}
	tables, err := c.ListTablesOfFamily(nftables.TableFamilyINet)
	if err != nil {
		return false, fmt.Errorf("nftables: список таблиц: %w", err)
	}
	for _, t := range tables {
		if t.Name != nftTable {
			continue
		}
		chains, err := c.ListChainsOfTableFamily(nftables.TableFamilyINet)
		if err != nil {
			return false, fmt.Errorf("nftables: список цепочек: %w", err)
		}
		for _, ch := range chains {
			if ch.Table != nil && ch.Table.Name == nftTable && ch.Name == nftChain {
				return false, nil // уже включено (например, после SIGKILL)
			}
		}
		if err := addRule(c, t); err != nil {
			return false, err
		}
		return true, nil
	}
	t := c.AddTable(&nftables.Table{Family: nftables.TableFamilyINet, Name: nftTable})
	if err := addRule(c, t); err != nil {
		return false, err
	}
	return true, nil
}

func addRule(c *nftables.Conn, t *nftables.Table) error {
	prio := nftables.ChainPriority(-400)
	ch := c.AddChain(&nftables.Chain{
		Name: nftChain, Table: t, Hooknum: nftables.ChainHookPrerouting,
		Priority: &prio, Type: nftables.ChainTypeFilter,
	})
	c.AddRule(&nftables.Rule{Table: t, Chain: ch, Exprs: []expr.Any{
		&expr.Immediate{Register: 1, Data: []byte{0, 0, 0, 0}},
		&expr.Ct{Key: expr.CtKeyMARK, SourceRegister: true, Register: 1},
	}})
	if err := c.Flush(); err != nil {
		return fmt.Errorf("nftables: добавить правило %s/%s: %w", nftTable, nftChain, err)
	}
	return nil
}

// ReleaseConntrack удаляет таблицу, созданную EnsureConntrack.
// Ошибки не критичны: оставшаяся таблица безвредна и будет переиспользована.
func ReleaseConntrack() error {
	c := &nftables.Conn{}
	tables, err := c.ListTablesOfFamily(nftables.TableFamilyINet)
	if err != nil {
		return err
	}
	for _, t := range tables {
		if t.Name == nftTable {
			c.DelTable(t)
			return c.Flush()
		}
	}
	return errors.New("nftables: таблица geo_watch не найдена")
}
