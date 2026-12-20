-- +goose Up
-- A removed server leaves history behind: past deployments, binlog files it held, where a service
-- last ran, and volumes it once held or that were moved from it. Removing it refused with a foreign
-- key error; those rows now forget the server instead. The API still refuses to remove a server that
-- runs services or holds live volumes.
ALTER TABLE deployments DROP CONSTRAINT deployments_node_id_fkey,
  ADD CONSTRAINT deployments_node_id_fkey FOREIGN KEY (node_id) REFERENCES nodes (id) ON DELETE SET NULL;
ALTER TABLE binlog_files DROP CONSTRAINT binlog_files_node_id_fkey,
  ADD CONSTRAINT binlog_files_node_id_fkey FOREIGN KEY (node_id) REFERENCES nodes (id) ON DELETE SET NULL;
ALTER TABLE service_instances DROP CONSTRAINT service_instances_node_id_fkey,
  ADD CONSTRAINT service_instances_node_id_fkey FOREIGN KEY (node_id) REFERENCES nodes (id) ON DELETE SET NULL;
ALTER TABLE volumes DROP CONSTRAINT volumes_node_id_fkey,
  ADD CONSTRAINT volumes_node_id_fkey FOREIGN KEY (node_id) REFERENCES nodes (id) ON DELETE SET NULL;
ALTER TABLE volumes DROP CONSTRAINT volumes_moved_from_node_fkey,
  ADD CONSTRAINT volumes_moved_from_node_fkey FOREIGN KEY (moved_from_node) REFERENCES nodes (id) ON DELETE SET NULL;

-- +goose Down
ALTER TABLE deployments DROP CONSTRAINT deployments_node_id_fkey,
  ADD CONSTRAINT deployments_node_id_fkey FOREIGN KEY (node_id) REFERENCES nodes (id);
ALTER TABLE binlog_files DROP CONSTRAINT binlog_files_node_id_fkey,
  ADD CONSTRAINT binlog_files_node_id_fkey FOREIGN KEY (node_id) REFERENCES nodes (id);
ALTER TABLE service_instances DROP CONSTRAINT service_instances_node_id_fkey,
  ADD CONSTRAINT service_instances_node_id_fkey FOREIGN KEY (node_id) REFERENCES nodes (id);
ALTER TABLE volumes DROP CONSTRAINT volumes_node_id_fkey,
  ADD CONSTRAINT volumes_node_id_fkey FOREIGN KEY (node_id) REFERENCES nodes (id);
ALTER TABLE volumes DROP CONSTRAINT volumes_moved_from_node_fkey,
  ADD CONSTRAINT volumes_moved_from_node_fkey FOREIGN KEY (moved_from_node) REFERENCES nodes (id);
